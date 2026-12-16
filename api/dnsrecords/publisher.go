package dnsrecords

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/tracing"
	"github.com/team-loco/loco/internal/tracespan"
)

const (
	publishSpan       = "dns_records.publish"
	recordsAttr       = "loco.dns.records"
	appliedAttr       = "loco.dns.applied"
	deletedAttr       = "loco.dns.deleted"
	fieldOwner        = "loco-api"
	managedByLabel    = "app.kubernetes.io/managed-by"
	managedByLoco     = "loco-api"
	wildcardObjectTag = "wildcard"
	dnsNameField      = "dnsName"
	recordTypeField   = "recordType"
	targetsField      = "targets"
)

var endpointKind = schema.GroupVersionKind{Group: "externaldns.k8s.io", Version: "v1alpha1", Kind: "DNSEndpoint"}

var errInvalidNamespace = errors.New("must be a Kubernetes namespace name")

// Config turns publishing on with the namespace the DNSEndpoint objects go in; an empty namespace turns it off.
type Config struct {
	Namespace string
}

// Enabled reports whether the API publishes DNS records.
func (c Config) Enabled() bool {
	return c.Namespace != ""
}

// Validate rejects a namespace Kubernetes would refuse.
func (c Config) Validate() error {
	if problems := validation.IsDNS1123Label(c.Namespace); len(problems) > 0 {
		return fmt.Errorf("%w: %q: %s", errInvalidNamespace, c.Namespace, strings.Join(problems, "; "))
	}
	return nil
}

// Publisher keeps one DNSEndpoint object per record name in a namespace, matching the records the clusters need.
type Publisher struct {
	queries   genDb.Querier
	client    client.Client
	namespace string
}

func NewPublisher(queries genDb.Querier, kube client.Client, namespace string) *Publisher {
	return &Publisher{queries: queries, client: kube, namespace: namespace}
}

// Run publishes the records the clusters need now.
func (p *Publisher) Run(ctx context.Context) error {
	ctx, span := tracing.Start(ctx, publishSpan)
	result, err := p.run(ctx)
	span.SetAttributes(
		attribute.Int(recordsAttr, result.records),
		attribute.Int(appliedAttr, result.applied),
		attribute.Int(deletedAttr, result.deleted),
	)
	tracespan.End(span, err)
	return err
}

func (p *Publisher) run(ctx context.Context) (published, error) {
	rows, err := p.queries.ListDNSClusters(ctx)
	if err != nil {
		return published{}, fmt.Errorf("list the clusters for DNS records: %w", err)
	}
	clusters := make([]Cluster, 0, len(rows))
	for _, row := range rows {
		clusters = append(clusters, Cluster{
			Region: row.Region, Domains: row.Domains, ObjectStore: row.ObjectStore, Addresses: row.GatewayAddresses,
		})
	}
	return p.publish(ctx, Desired(clusters))
}

type published struct {
	records, applied, deleted int
}

// publish applies each changed object and deletes the labeled ones no record needs. One object's failure
// leaves the others to be published.
func (p *Publisher) publish(ctx context.Context, records []Record) (published, error) {
	desired := endpointSpecs(records)
	existing := &unstructured.UnstructuredList{}
	existing.SetGroupVersionKind(endpointKind.GroupVersion().WithKind(endpointKind.Kind + "List"))
	err := p.client.List(ctx, existing,
		client.InNamespace(p.namespace), client.MatchingLabels{managedByLabel: managedByLoco})
	if err != nil {
		return published{}, fmt.Errorf("list DNSEndpoints in %s: %w", p.namespace, err)
	}
	current := map[string]any{}
	for _, item := range existing.Items {
		current[item.GetName()] = item.Object["spec"]
	}
	result := published{records: len(records)}
	var errs []error
	for name, spec := range desired {
		if held, found := current[name]; found && equality.Semantic.DeepEqual(held, spec) {
			continue
		}
		if err := p.apply(ctx, name, spec); err != nil {
			errs = append(errs, err)
			continue
		}
		result.applied++
	}
	for name := range current {
		if _, found := desired[name]; found {
			continue
		}
		if err := p.delete(ctx, name); err != nil {
			errs = append(errs, err)
			continue
		}
		result.deleted++
	}
	if result.applied > 0 || result.deleted > 0 {
		slog.InfoContext(ctx, "published DNS records",
			"namespace", p.namespace, "applied", result.applied, "deleted", result.deleted)
	}
	return result, errors.Join(errs...)
}

func (p *Publisher) apply(ctx context.Context, name string, spec map[string]any) error {
	endpoint := &unstructured.Unstructured{}
	endpoint.SetGroupVersionKind(endpointKind)
	endpoint.SetNamespace(p.namespace)
	endpoint.SetName(name)
	endpoint.SetLabels(map[string]string{managedByLabel: managedByLoco})
	endpoint.Object["spec"] = spec
	err := p.client.Apply(ctx, client.ApplyConfigurationFromUnstructured(endpoint),
		client.FieldOwner(fieldOwner), client.ForceOwnership)
	if err != nil {
		return fmt.Errorf("apply DNSEndpoint %s/%s: %w", p.namespace, name, err)
	}
	return nil
}

func (p *Publisher) delete(ctx context.Context, name string) error {
	endpoint := &unstructured.Unstructured{}
	endpoint.SetGroupVersionKind(endpointKind)
	endpoint.SetNamespace(p.namespace)
	endpoint.SetName(name)
	if err := p.client.Delete(ctx, endpoint); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete DNSEndpoint %s/%s: %w", p.namespace, name, err)
	}
	return nil
}

// endpointSpecs groups the records into one DNSEndpoint spec per name, keyed by the object's name, so a
// record that changes type changes in one write. The values have the types a read from the API server
// decodes to, so an unchanged object compares equal.
func endpointSpecs(records []Record) map[string]map[string]any {
	endpoints := map[string][]any{}
	for _, record := range records {
		targets := make([]any, 0, len(record.Targets))
		for _, target := range record.Targets {
			targets = append(targets, target)
		}
		name := objectName(record.Name)
		endpoints[name] = append(endpoints[name], map[string]any{
			dnsNameField:    record.Name,
			recordTypeField: record.Type,
			targetsField:    targets,
		})
	}
	specs := make(map[string]map[string]any, len(endpoints))
	for name, list := range endpoints {
		specs[name] = map[string]any{"endpoints": list}
	}
	return specs
}

// objectName names a record's object after its DNS name, with the wildcard label spelled out.
func objectName(dnsName string) string {
	return strings.ToLower(strings.Replace(dnsName, "*", wildcardObjectTag, 1))
}
