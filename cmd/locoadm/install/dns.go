package install

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/team-loco/loco/cmd/internal/install"
	"github.com/team-loco/loco/internal/rpc"
)

const (
	readinessInterval = 2 * time.Second
	readinessTimeout  = 10 * time.Second
	// recordsTimeout is how long a finished installation waits for a load balancer's address.
	recordsTimeout = 2 * time.Minute
)

var gatewayResource = schema.GroupVersionResource{
	Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways",
}

// gateway is what DNS records of a Gateway need: the hostnames it serves and where it answers.
type gateway struct {
	hostnames, addresses []string
}

// awaitControlPlane returns once the control plane on this cluster answers at its public address. Until then
// it prints the DNS records the operator creates, unless dns.enabled has Loco publish them.
func awaitControlPlane(cmd *cobra.Command, cluster *install.Cluster, directory install.Directory) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	api, err := install.ControlPlaneURL(directory.Values[install.Worker])
	if err != nil {
		return err
	}
	parsed, err := url.Parse(api)
	if err != nil {
		return err
	}
	client := readinessClient()
	recordsShown := publishesDNS(directory)
	var shown string
	for {
		problem := readiness(ctx, client, api)
		if problem == "" {
			return nil
		}
		if !recordsShown {
			serving, gatewayErr := gatewayServing(ctx, cluster.Config(), parsed.Hostname())
			if gatewayErr != nil {
				problem += "; " + gatewayErr.Error()
			} else {
				fmt.Fprintln(out, "Create these DNS records:")
				if err = printRecords(cmd, serving); err != nil {
					return err
				}
				recordsShown = true
			}
		}
		if problem != shown && ctx.Err() == nil {
			fmt.Fprintf(out, "Waiting for %s: %s\n", api, problem)
			shown = problem
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("stopped waiting for %s; to continue, run %s", api, commandLine(cmd))
		case <-time.After(readinessInterval):
		}
	}
}

// showRecords prints the records of the worker's applications, or of the control plane when no worker is installed,
// unless dns.enabled has Loco publish them. It waits up to timeout for the Gateway's address.
func showRecords(
	cmd *cobra.Command,
	cluster *install.Cluster,
	directory install.Directory,
	timeout time.Duration,
) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	hostname, records, err := recordsToShow(directory)
	if err != nil {
		return err
	}
	if hostname == "" || publishesDNS(directory) {
		return nil
	}
	expired := time.After(timeout)
	serving, err := gatewayServing(ctx, cluster.Config(), hostname)
	if err != nil && ctx.Err() == nil {
		fmt.Fprintf(out, "Waiting up to %s for the %s: %v\n", timeout, records, err)
	}
	for err != nil {
		select {
		case <-ctx.Done():
			return fmt.Errorf("stopped waiting for the %s; to print them, run %s", records, commandLine(cmd))
		case <-expired:
			_, err = fmt.Fprintf(out,
				"The %s are not known yet: %v; to print them, run %s\n", records, err, commandLine(cmd))
			return err
		case <-time.After(readinessInterval):
			serving, err = gatewayServing(ctx, cluster.Config(), hostname)
		}
	}
	_, hasControlPlane := directory.Values[install.ControlPlane]
	if hasControlPlane {
		fmt.Fprintf(out, "Create these %s:\n", records)
	} else {
		fmt.Fprintf(out, "Create these %s, unless the control plane has dns.enabled:\n", records)
	}
	return printRecords(cmd, serving)
}

// recordsToShow names a hostname of the Gateway a finished installation needs records for, and those records.
func recordsToShow(directory install.Directory) (hostname, records string, err error) {
	worker, hasWorker := directory.Values[install.Worker]
	if !hasWorker {
		controlPlane := directory.Values[install.ControlPlane]
		return text(controlPlane, "controlPlaneHostname"), "DNS records for the control plane", nil
	}
	domains, _, err := unstructured.NestedStringSlice(worker, "global", "domain", "apps")
	if err != nil {
		return "", "", fmt.Errorf("read global.domain.apps in loco-worker.yaml: %w", err)
	}
	if len(domains) > 0 {
		hostname = "*." + domains[0]
	}
	return hostname, "DNS records for applications", nil
}

func publishesDNS(directory install.Directory) bool {
	enabled, _, err := unstructured.NestedBool(directory.Values[install.ControlPlane], "dns", "enabled")
	return err == nil && enabled
}

func readinessClient() *http.Client {
	client := rpc.NewHTTPClient()
	client.Timeout = readinessTimeout
	return client
}

// readiness asks the API's readiness URL and returns why it does not answer, or "" when it does.
func readiness(ctx context.Context, client *http.Client, api string) string {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"/readyz", http.NoBody)
	if err != nil {
		return err.Error()
	}
	response, err := client.Do(request)
	if err == nil {
		defer response.Body.Close()
		if response.StatusCode == http.StatusOK {
			return ""
		}
		return fmt.Sprintf("it answers HTTP %d", response.StatusCode)
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return "its name does not resolve"
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return "its certificate is not trusted yet"
	}
	return "it does not accept connections"
}

// gatewayServing finds the Gateway with a listener for hostname and fails until it has an address.
func gatewayServing(ctx context.Context, config *rest.Config, hostname string) (gateway, error) {
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return gateway{}, fmt.Errorf("initialize Kubernetes client: %w", err)
	}
	listed, err := client.Resource(gatewayResource).List(ctx, metav1.ListOptions{})
	if err != nil {
		return gateway{}, fmt.Errorf("list Gateways: %w", err)
	}
	for _, item := range listed.Items {
		found := gateway{
			hostnames: fields(item.Object, "hostname", "spec", "listeners"),
			addresses: fields(item.Object, "value", "status", "addresses"),
		}
		if !slices.Contains(found.hostnames, hostname) {
			continue
		}
		if len(found.addresses) == 0 {
			return gateway{}, fmt.Errorf("the Gateway of %s has no address", hostname)
		}
		return found, nil
	}
	return gateway{}, fmt.Errorf("no Gateway on this cluster serves %s", hostname)
}

// fields returns the distinct values of field in the objects listed at path.
func fields(object map[string]any, field string, path ...string) []string {
	items, _, err := unstructured.NestedSlice(object, path...)
	if err != nil {
		return nil
	}
	var values []string
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if value := text(entry, field); value != "" && !slices.Contains(values, value) {
			values = append(values, value)
		}
	}
	return values
}

func printRecords(cmd *cobra.Command, serving gateway) error {
	table := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
	for _, hostname := range serving.hostnames {
		for _, address := range serving.addresses {
			fmt.Fprintf(table, "  %s\t%s\t%s\n", hostname, recordType(address), address)
		}
	}
	return table.Flush()
}

func recordType(address string) string {
	ip, err := netip.ParseAddr(address)
	switch {
	case err != nil:
		return "CNAME"
	case ip.Unmap().Is4():
		return "A"
	default:
		return "AAAA"
	}
}
