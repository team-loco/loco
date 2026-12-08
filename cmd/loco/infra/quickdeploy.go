package infra

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/team-loco/loco/cmd/internal/ui"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	domainv1 "github.com/team-loco/loco/gen/go/loco/domain/v1"
	githubv1 "github.com/team-loco/loco/gen/go/loco/github/v1"
	"github.com/team-loco/loco/internal/locofile"
	"sigs.k8s.io/yaml"
)

const (
	domainSuffixLength = 4
	domainAlphabetSize = 26
)

var (
	errQuickDeployFlags    = errors.New("flags for a new service need no loco.yaml: remove it or pass --no-file")
	errNoFileName          = errors.New("--no-file needs a service name: pass it as an argument or with --name")
	errNameConflict        = errors.New("set the service name with either an argument or --name")
	errMultipleNames       = errors.New("without loco.yaml, deploy one service at a time")
	errDomainConflict      = errors.New("--domain and --private cannot be used together")
	errUnsafeDirectoryName = errors.New("directory name has no usable letters or digits; set --name")
	errDomainUnavailable   = errors.New("generated public hostname is unavailable; set --domain")
	errDomainWithoutPort   = errors.New("a domain needs --port; without a port the service runs as a worker")
)

func loadDeployFile(cmd *cobra.Command, filePath string) (*locofile.File, []byte, bool, error) {
	noFile, err := cmd.Flags().GetBool("no-file")
	if err != nil {
		return nil, nil, false, err
	}
	if noFile {
		return nil, nil, true, nil
	}
	file, data, err := loadLocoFile(filePath)
	quickDeploy := errors.Is(err, os.ErrNotExist) && !cmd.Flags().Changed("file")
	if err != nil && !quickDeploy {
		return nil, nil, false, err
	}
	if !quickDeploy && changedQuickDeployFlag(cmd) {
		return nil, nil, false, errQuickDeployFlags
	}
	return file, data, quickDeploy, nil
}

func changedQuickDeployFlag(cmd *cobra.Command) bool {
	for _, name := range []string{
		"name", "port", "region", "domain", "private", "dockerfile", "context", "repo", "branch", "root",
	} {
		if cmd.Flags().Changed(name) {
			return true
		}
	}
	return false
}

// buildQuickDeploy returns the file a deploy without loco.yaml applies. A service with a saved
// repository source that the deploy builds from the directory keeps that source in the file, and
// upload is then the directory build to run in its place; it is nil otherwise.
func buildQuickDeploy(
	cmd *cobra.Command,
	names []string,
	t cmdutil.Target,
) (file *locofile.File, data []byte, upload *buildTarget, err error) {
	name, err := quickServiceName(cmd, names)
	if err != nil {
		return nil, nil, nil, err
	}
	config, err := fetchConfig(cmd)
	if err != nil {
		return nil, nil, nil, err
	}
	defaults := config.GetServiceDefaults()
	var port *int32
	if cmd.Flags().Changed("port") {
		flagPort, portErr := cmd.Flags().GetInt32("port")
		if portErr != nil {
			return nil, nil, nil, portErr
		}
		port = &flagPort
	}
	region, err := cmd.Flags().GetString("region")
	if err != nil {
		return nil, nil, nil, err
	}
	if region == "" {
		ctx := cmd.Context()
		region, err = fetchDefaultRegion(ctx, t, config.GetDefaultRegion())
		if err != nil {
			return nil, nil, nil, err
		}
	}
	domain, err := quickDomain(cmd, t, name, region, port != nil)
	if err != nil {
		return nil, nil, nil, err
	}
	dockerfile, err := cmd.Flags().GetString("dockerfile")
	if err != nil {
		return nil, nil, nil, err
	}
	contextDir, err := cmd.Flags().GetString("context")
	if err != nil {
		return nil, nil, nil, err
	}
	repo, err := cmd.Flags().GetString("repo")
	if err != nil {
		return nil, nil, nil, err
	}
	branch, err := cmd.Flags().GetString("branch")
	if err != nil {
		return nil, nil, nil, err
	}
	if repo != "" {
		if contextDir, err = cmd.Flags().GetString("root"); err != nil {
			return nil, nil, nil, err
		}
	}
	image, err := cmd.Flags().GetString("image")
	if err != nil {
		return nil, nil, nil, err
	}
	if cmd.Flags().Changed("image") && strings.TrimSpace(image) == "" {
		return nil, nil, nil, errEmptyImage
	}
	minReplicas := defaults.GetMinReplicas()
	maxReplicas := defaults.GetMaxReplicas()
	service := locofile.Service{
		Port:       port,
		Dockerfile: dockerfile,
		Context:    contextDir,
		Repo:       repo,
		Branch:     branch,
		Image:      image,
		Regions: map[string]locofile.Region{region: {
			CPU:      defaults.GetCpu(),
			Memory:   defaults.GetMemory(),
			Replicas: &locofile.Replicas{Min: new(minReplicas), Max: new(maxReplicas)},
		}},
	}
	if domain != "" {
		service.Domains = []string{domain}
	}
	if repo == "" && image == "" {
		if upload, err = keepSavedSource(cmd.Context(), t, name, &service); err != nil {
			return nil, nil, nil, err
		}
	}
	generated := locofile.File{
		Version:  locofile.Version,
		Partial:  name,
		Services: map[string]locofile.Service{name: service},
	}
	data, err = yaml.Marshal(generated)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("render deployment: %w", err)
	}
	file, err = locofile.Parse(data)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("generated deployment: %w", err)
	}
	return file, data, upload, nil
}

// keepSavedSource writes the service's saved repository source in the environment into service, so
// the apply keeps it, and returns the directory build that replaces the repository build; it
// returns nil for a service with no saved source.
func keepSavedSource(
	ctx context.Context,
	t cmdutil.Target,
	name string,
	service *locofile.Service,
) (*buildTarget, error) {
	res, err := t.Service(ctx, name)
	if connect.CodeOf(err) == connect.CodeNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	saved, err := t.Clients.GitHub.GetSource(ctx, &githubv1.GetSourceRequest{
		ResourceId: res.GetId(), EnvironmentId: t.Environment.GetId(),
	})
	if err != nil {
		return nil, fmt.Errorf("read the saved source of %s: %w", name, err)
	}
	source := saved.GetSource()
	if source == nil {
		return nil, nil
	}
	upload := &buildTarget{
		name: name, dockerfile: service.Dockerfile, context: cmp.Or(service.Context, locofile.DefaultContext),
	}
	service.Repo = source.GetRepository()
	service.Branch = source.GetBranch()
	service.Context = source.GetFolder()
	service.Dockerfile = source.GetDockerfilePath()
	return upload, nil
}

func quickServiceName(cmd *cobra.Command, names []string) (string, error) {
	if len(names) > 1 {
		return "", errMultipleNames
	}
	name, err := cmd.Flags().GetString("name")
	if err != nil {
		return "", err
	}
	if name != "" && len(names) > 0 {
		return "", errNameConflict
	}
	if len(names) == 1 {
		name = names[0]
	}
	noFile, err := cmd.Flags().GetBool("no-file")
	if err != nil {
		return "", err
	}
	if name == "" && noFile {
		return "", errNoFileName
	}
	yes, err := cmd.Flags().GetBool("yes")
	if err != nil {
		return "", err
	}
	if name == "" && ui.IsInteractive() && !yes {
		name, err = cmdutil.AskString(cmd, "Service name (press Enter to use the directory name): ")
		if err != nil {
			return "", fmt.Errorf("read service name: %w", err)
		}
	}
	if name == "" {
		name, err = directoryServiceName()
		if err != nil {
			return "", err
		}
	}
	if !locofile.IsDNSLabel(name) {
		return "", fmt.Errorf("service slug %q: %w", name, locofile.ErrInvalidName)
	}
	return name, nil
}

func directoryServiceName() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("get current directory: %w", err)
	}
	name := locofile.Slug(filepath.Base(dir))
	if name == "" {
		return "", errUnsafeDirectoryName
	}
	return name, nil
}

// quickDomain is the service's public hostname. Only a service with a port takes traffic, so a
// worker gets none.
func quickDomain(cmd *cobra.Command, t cmdutil.Target, name, region string, hasPort bool) (string, error) {
	domain, err := cmd.Flags().GetString("domain")
	if err != nil {
		return "", err
	}
	private, err := cmd.Flags().GetBool("private")
	if err != nil {
		return "", err
	}
	if private && domain != "" {
		return "", errDomainConflict
	}
	if !hasPort {
		if domain != "" {
			return "", errDomainWithoutPort
		}
		return "", nil
	}
	if !private && domain == "" {
		ctx := cmd.Context()
		appDomain, domainErr := servedDomain(ctx, t, region)
		if domainErr != nil {
			return "", domainErr
		}
		return generatedDomain(ctx, t, name, appDomain)
	}
	return domain, nil
}

func generatedDomain(ctx context.Context, t cmdutil.Target, name, appDomain string) (string, error) {
	base := domainBase(name)
	existing, err := existingGeneratedDomain(ctx, t, name, base, appDomain)
	if err != nil || existing != "" {
		return existing, err
	}
	client := t.Clients.Domain
	candidate := base + domainSuffix(t.WorkspaceID, t.Environment.GetId(), name) + "." + appDomain
	request := &domainv1.CheckDomainAvailabilityRequest{Domain: candidate}
	response, checkErr := client.CheckDomainAvailability(ctx, request)
	if checkErr != nil {
		return "", fmt.Errorf("check public hostname %s: %w", candidate, checkErr)
	}
	if !response.GetIsAvailable() {
		return "", fmt.Errorf("%w: %s", errDomainUnavailable, candidate)
	}
	return candidate, nil
}

func existingGeneratedDomain(ctx context.Context, t cmdutil.Target, name, base, appDomain string) (string, error) {
	res, err := t.Service(ctx, name)
	if connect.CodeOf(err) == connect.CodeNotFound {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for _, assigned := range res.GetDomains() {
		if assigned.GetEnvironmentId() != t.Environment.GetId() {
			continue
		}
		domain := assigned.GetDomain()
		if !strings.HasPrefix(domain, base) || !strings.HasSuffix(domain, "."+appDomain) {
			continue
		}
		if isDomainSuffix(strings.TrimSuffix(strings.TrimPrefix(domain, base), "."+appDomain)) {
			return domain, nil
		}
	}
	return "", nil
}

func domainBase(name string) string {
	if len(name) > locofile.MaxServiceNameLength-domainSuffixLength-1 {
		name = strings.TrimSuffix(name[:locofile.MaxServiceNameLength-domainSuffixLength-1], "-")
	}
	return name + "-"
}

func domainSuffix(workspaceID, environmentID, name string) string {
	input := workspaceID + "/" + environmentID + "/" + name
	hash := sha256.Sum256([]byte(input))
	value := binary.BigEndian.Uint32(hash[:])
	suffix := [domainSuffixLength]byte{}
	for index := domainSuffixLength - 1; index >= 0; index-- {
		suffix[index] = 'a' + byte(value%domainAlphabetSize)
		value /= domainAlphabetSize
	}
	return string(suffix[:])
}

func isDomainSuffix(suffix string) bool {
	if len(suffix) != domainSuffixLength {
		return false
	}
	for _, char := range suffix {
		if char < 'a' || char > 'z' {
			return false
		}
	}
	return true
}
