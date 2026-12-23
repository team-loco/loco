package install

import (
	"cmp"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/team-loco/loco/cmd/internal/auth"
	"github.com/team-loco/loco/cmd/internal/enroll"
	"github.com/team-loco/loco/cmd/internal/host"
	"github.com/team-loco/loco/cmd/internal/install"
	"github.com/team-loco/loco/cmd/internal/keychain"
	"github.com/team-loco/loco/cmd/internal/login"
	userv1 "github.com/team-loco/loco/gen/go/loco/user/v1"
	"github.com/team-loco/loco/internal/platformrelease"
	"github.com/team-loco/loco/internal/rpc"
)

var errNoTokenSecret = errors.New(
	"the worker has not enrolled and its agent would read no join token; set agent.joinToken.existingSecret in " +
		"loco-worker.yaml to the Secret install writes, such as " + enroll.TokenSecret + ", without agent.joinToken.value",
)

// checkWorker stops an installation whose worker could not be registered, before anything changes. A control
// plane on this cluster that does not answer cannot be asked; Plan then runs once the installation repaired it.
func checkWorker(cmd *cobra.Command, cluster *install.Cluster, directory install.Directory, name string) error {
	if _, installsWorker := directory.Values[install.Worker]; !installsWorker {
		return nil
	}
	api, err := apiURL(directory)
	if err != nil {
		return err
	}
	_, singleCluster := directory.Values[install.ControlPlane]
	if !singleCluster {
		_, err = planWorker(cmd, cluster, directory, name)
		return err
	}
	_, _, installed, err := cluster.Installed(install.ControlPlane)
	if err != nil {
		return err
	}
	if installed && readiness(cmd.Context(), readinessClient(), api) == "" {
		_, err = planWorker(cmd, cluster, directory, name)
		return err
	}
	if !installed && tokenSecret(directory).Name == "" {
		return errNoTokenSecret
	}
	return enroll.CheckRegionCode(target(directory, name))
}

// registerWorker registers the cluster as name and delivers its join token.
func registerWorker(cmd *cobra.Command, cluster *install.Cluster, directory install.Directory, name string) error {
	plan, err := planWorker(cmd, cluster, directory, name)
	if err != nil {
		return err
	}
	id, err := plan.Apply(cmd.Context())
	if err != nil {
		return err
	}
	state := "delivered its join token"
	if plan.Enrolled {
		state = "already enrolled"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Worker %s is registered as %s: %s\n", name, id, state)
	if plan.Paused {
		fmt.Fprintf(cmd.OutOrStdout(),
			"Worker %s is paused and takes no workloads; to change that, run locoadm cluster resume %s\n", name, id)
	}
	return nil
}

func planWorker(
	cmd *cobra.Command,
	cluster *install.Cluster,
	directory install.Directory,
	name string,
) (*enroll.Registration, error) {
	clients, err := signIn(cmd, directory)
	if err != nil {
		return nil, err
	}
	token := tokenSecret(directory)
	kubeContext, err := cmd.Flags().GetString("kube-context")
	if err != nil {
		return nil, err
	}
	worker, err := enroll.NewWorker(cluster.Config(), kubeContext, token)
	if err != nil {
		return nil, err
	}
	plan, err := enroll.Plan(cmd.Context(), clients, worker, target(directory, name))
	if err != nil {
		return nil, err
	}
	if !plan.Enrolled && token.Name == "" {
		return nil, errNoTokenSecret
	}
	return plan, nil
}

// tokenSecret is the Secret the worker chart mounts for the agent. Its name is empty when the chart mounts none.
func tokenSecret(directory install.Directory) enroll.SecretKey {
	values := directory.Values[install.Worker]
	return enroll.SecretKey{
		Namespace: platformrelease.Namespace,
		Name:      text(values, "agent", "joinToken", "existingSecret"),
		Key:       cmp.Or(text(values, "agent", "joinToken", "secretKey"), enroll.TokenKey),
	}
}

// signIn returns clients for the stored session, or signs in as locoadm login does when the API accepts none.
func signIn(cmd *cobra.Command, directory install.Directory) (*rpc.Clients, error) {
	ctx := cmd.Context()
	api, err := apiURL(directory)
	if err != nil {
		return nil, err
	}
	store, err := keychain.ForCurrentUser()
	if err != nil {
		return nil, err
	}
	if token, tokenErr := auth.FreshToken(ctx, api, store); tokenErr == nil {
		clients := rpc.ForHost(api, token.Token)
		_, err = clients.User.WhoAmI(ctx, &userv1.WhoAmIRequest{})
		if err == nil {
			return clients, nil
		}
		if connect.CodeOf(err) != connect.CodeUnauthenticated {
			return nil, fmt.Errorf("check the session at %s: %w", api, err)
		}
		if err = store.Delete(); err != nil {
			return nil, fmt.Errorf("delete the session %s refused: %w", api, err)
		}
	}
	device, err := cmd.Flags().GetBool("device")
	if err != nil {
		return nil, err
	}
	web := text(directory.Values[install.ControlPlane], "api", "env", "WEB_URL")
	err = login.Run(ctx, login.Options{
		Command: withoutDevice(cmd),
		Version: cmd.Root().Version,
		APIHost: api,
		WebHost: strings.TrimRight(web, "/"),
		// A worker's values hold no dashboard URL; the API names its own in a device sign-in.
		Device: device || web == "",
		Store:  store,
	})
	if err != nil {
		return nil, err
	}
	token, err := auth.FreshToken(ctx, api, store)
	if err != nil {
		return nil, err
	}
	return rpc.ForHost(api, token.Token), nil
}

func apiURL(directory install.Directory) (string, error) {
	api := text(directory.Values[install.Worker], "env", "CONTROL_PLANE_URL")
	if _, err := host.ParseURL("env.CONTROL_PLANE_URL in loco-worker.yaml", api); err != nil {
		return "", err
	}
	return strings.TrimRight(api, "/"), nil
}

func target(directory install.Directory, name string) enroll.Target {
	region := text(directory.Values[install.Worker], "global", "region")
	settings := []string{"global.region in loco-worker.yaml"}
	controlPlane := directory.Values[install.ControlPlane]
	if text(controlPlane, "platformTelemetry", "region") != "" {
		settings = append(settings, "platformTelemetry.region in loco-control-plane.yaml")
	}
	if text(controlPlane, "defaultRegion") != "" {
		settings = append(settings, "defaultRegion in loco-control-plane.yaml")
	}
	signIn := "locoadm login"
	if web := text(controlPlane, "api", "env", "WEB_URL"); web != "" {
		signIn += " --api " + text(directory.Values[install.Worker], "env", "CONTROL_PLANE_URL") + " --web " + web
	}
	return enroll.Target{Name: name, Region: region, RegionSettings: strings.Join(settings, " and "), Login: signIn}
}

// text is the string at path in values, or "" when values hold none there.
func text(values map[string]any, path ...string) string {
	value, found, err := unstructured.NestedString(values, path...)
	if err != nil || !found {
		return ""
	}
	return value
}

// commandLine is the running command, for errors that ask for a rerun.
func commandLine(cmd *cobra.Command) string {
	if cmd.Flags().Changed("device") {
		return withoutDevice(cmd) + " --device"
	}
	return withoutDevice(cmd)
}

// withoutDevice is commandLine without --device, which sign-in errors add themselves.
func withoutDevice(cmd *cobra.Command) string {
	words := append([]string{cmd.CommandPath()}, cmd.Flags().Args()...)
	cmd.Flags().Visit(func(flag *pflag.Flag) {
		if flag.Name != "device" {
			words = append(words, "--"+flag.Name, flag.Value.String())
		}
	})
	for index, word := range words[1:] {
		if strings.ContainsFunc(word, special) {
			words[index+1] = "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
		}
	}
	return strings.Join(words, " ")
}

// special reports whether a shell may read r as more than itself.
func special(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_./:@%+=,", r)
}
