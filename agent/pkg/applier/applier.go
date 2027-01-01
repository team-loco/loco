package applier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/agent/pkg/kube"
	"github.com/team-loco/loco/agent/pkg/registrycred"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	placementKind = "Placement"
)

var (
	ErrInvalidPayload    = errors.New("invalid payload")
	ErrStaleRevision     = errors.New("revision is older than the one applied")
	errNoTypeSpec        = errors.New("env secret needs the spec of the placement's type")
	ErrPlacementDeleting = errors.New("placement cleanup is still in progress")
	// ErrPlacementKept is an older copy of a resource that holds data, which goes only when Loco or an operator
	// deletes it by its own ID.
	ErrPlacementKept = errors.New("this region still has an older copy of this resource with its data; " +
		"unless Loco is already deleting that copy, the region's operator must delete it")
	errNoEnvironmentID = errors.New("placement has no environment id")
	errNoWorkspaceID   = errors.New("placement has no workspace id")

	errEnvSecretRevision = errors.New("env secret revision differs from the apply revision")
)

// Applier handles applying Kubernetes resources.
type Applier struct {
	client client.Client
	// placements reads Placements for pruning; the agent passes its synced Placement cache.
	placements      client.Reader
	namespacePrefix string
	pullSecrets     *registrycred.Manager
	namespace       string
	// pruning keeps a prune from seeing an apply's namespace without its Placement; applies share it
	// and a prune holds it alone.
	pruning sync.RWMutex
}

// New creates a new Applier for the given cluster config.
func New(
	cfg *rest.Config,
	placements client.Reader,
	namespace, namespacePrefix string,
	pullSecrets *registrycred.Manager,
) (*Applier, error) {
	scheme, err := kube.NewScheme()
	if err != nil {
		return nil, err
	}

	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes client: %w", err)
	}

	a := NewWithClient(c, namespace, namespacePrefix, pullSecrets)
	a.placements = placements
	return a, nil
}

// NewWithClient creates an Applier that reads and writes through the given client.
func NewWithClient(
	c client.Client,
	namespace, namespacePrefix string,
	pullSecrets *registrycred.Manager,
) *Applier {
	return &Applier{
		client:          c,
		placements:      c,
		namespacePrefix: namespacePrefix,
		pullSecrets:     pullSecrets,
		namespace:       namespace,
	}
}

type EnvSecret struct {
	Revision int64
	Data     map[string][]byte
}

type Placement struct {
	ID            string
	Revision      int64
	ResourceID    string
	EnvironmentID string
	Application   []byte
	EnvSecret     *EnvSecret
	Traceparent   string
}

func (a *Applier) ApplyPlacement(ctx context.Context, placement Placement) error {
	var payload locoControllerV1.PlacementPayload
	if err := json.Unmarshal(placement.Application, &payload); err != nil {
		return fmt.Errorf("%w: unmarshal placement: %w", ErrInvalidPayload, err)
	}
	if placement.ID == "" {
		return fmt.Errorf("%w: placement has no id", ErrInvalidPayload)
	}
	if placement.ResourceID == "" {
		return fmt.Errorf("%w: placement has no resource_id", ErrInvalidPayload)
	}
	if payload.AppSpec == nil {
		return fmt.Errorf("%w: placement has no app_spec", ErrInvalidPayload)
	}
	if payload.AppSpec.EnvironmentID == "" {
		return fmt.Errorf("%w: %w", ErrInvalidPayload, errNoEnvironmentID)
	}
	if placement.EnvSecret != nil && placement.EnvSecret.Revision != placement.Revision {
		return fmt.Errorf("%w: %w: env secret %d, apply %d",
			ErrInvalidPayload, errEnvSecretRevision, placement.EnvSecret.Revision, placement.Revision)
	}
	placement.EnvironmentID = payload.AppSpec.EnvironmentID
	if err := setEnvSecretRef(payload.AppSpec, placement); err != nil {
		return err
	}
	if a.pullSecrets != nil {
		defer a.pullSecrets.Hold(payload.AppSpec.WorkspaceID)()
	}
	if err := a.ensurePullSecret(ctx, payload.AppSpec); err != nil {
		return err
	}

	name := locoControllerV1.PlacementName(placement.ResourceID)
	a.pruning.RLock()
	defer a.pruning.RUnlock()
	return retry.OnError(retry.DefaultRetry, isWriteRace, func() error {
		if err := a.ensureNamespace(ctx, payload.AppSpec); err != nil {
			return err
		}
		live, err := a.readPlacement(ctx, name, placement)
		if err != nil {
			return err
		}
		if err := a.applyPlacement(ctx, name, live, placement, payload.AppSpec); err != nil {
			return err
		}
		if placement.EnvSecret == nil {
			return a.deleteEnvSecret(ctx, live.secret)
		}
		secretStaged := live.secret != nil && live.secretRevision == placement.Revision &&
			live.secret.Labels[locoControllerV1.KeyPlacementID] == placement.ID
		if secretStaged {
			return nil
		}
		return a.writeEnvSecret(ctx, live, placement)
	})
}

// ensurePullSecret writes the workspace's image-pull Secret before a placement that pulls an image;
// a placement that only holds data pulls none.
func (a *Applier) ensurePullSecret(ctx context.Context, spec *locoControllerV1.PlacementSpec) error {
	if a.pullSecrets == nil || spec.HoldsData() {
		return nil
	}
	if spec.WorkspaceID == "" {
		return fmt.Errorf("%w: %w", ErrInvalidPayload, errNoWorkspaceID)
	}
	if err := a.pullSecrets.Ensure(ctx, spec.WorkspaceID); err != nil {
		return fmt.Errorf("registry pull Secret: %w", err)
	}
	return nil
}

func isWriteRace(err error) bool {
	return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
}

type livePlacement struct {
	placement      *locoControllerV1.Placement
	secret         *corev1.Secret
	secretRevision int64
}

func (a *Applier) readPlacement(ctx context.Context, name string, placement Placement) (livePlacement, error) {
	var live livePlacement
	app, err := a.getPlacement(ctx, name, placement.EnvironmentID)
	if client.IgnoreNotFound(err) != nil {
		return live, err
	}
	if err == nil {
		if !app.DeletionTimestamp.IsZero() {
			return live, placementDeletionPending(name)
		}
		live.placement = app
		if app.Spec.PlacementID != "" && app.Spec.PlacementID != placement.ID {
			if app.Spec.HoldsData() {
				return live, fmt.Errorf("Placement %s: %w", name, ErrPlacementKept)
			}
			return live, placementDeletionPending(name)
		}
		storedID, storedRevision, ok := app.Placement()
		if ok && storedID == placement.ID && storedRevision > placement.Revision {
			return live, fmt.Errorf("%w: have %d, got %d", ErrStaleRevision, storedRevision, placement.Revision)
		}
	}
	secret := &corev1.Secret{}
	key := client.ObjectKey{
		Namespace: a.namespace,
		Name:      locoControllerV1.StagedEnvSecretName(placement.ID),
	}
	err = a.client.Get(ctx, key, secret)
	if apierrors.IsNotFound(err) {
		return live, nil
	}
	if err != nil {
		return live, fmt.Errorf("failed to read env Secret: %w", err)
	}
	live.secret = secret
	revision, ok := locoControllerV1.EnvSecretRevision(secret.Labels)
	if !ok {
		return live, nil
	}
	live.secretRevision = revision
	if placement.EnvSecret != nil && revision > placement.Revision {
		return live, fmt.Errorf("%w: env Secret has %d, got %d", ErrStaleRevision, revision, placement.Revision)
	}
	return live, nil
}

func (a *Applier) getPlacement(ctx context.Context, name, environmentID string) (*locoControllerV1.Placement, error) {
	app := &locoControllerV1.Placement{}
	key := client.ObjectKey{
		Namespace: locoControllerV1.EnvironmentNamespace(a.namespacePrefix, environmentID),
		Name:      name,
	}
	if err := a.client.Get(ctx, key, app); err != nil {
		if client.IgnoreNotFound(err) == nil {
			return nil, err
		}
		return nil, fmt.Errorf("failed to read Placement: %w", err)
	}
	return app, nil
}

func (a *Applier) applyPlacement(
	ctx context.Context,
	name string,
	live livePlacement,
	placement Placement,
	spec *locoControllerV1.PlacementSpec,
) error {
	resourceVersion := ""
	if live.placement != nil {
		resourceVersion = live.placement.ResourceVersion
	}
	applyConfig, err := placementApplyConfiguration(
		name,
		locoControllerV1.EnvironmentNamespace(a.namespacePrefix, spec.EnvironmentID),
		resourceVersion,
		placement,
		spec,
	)
	if err != nil {
		return err
	}
	if applyErr := a.client.Apply(
		ctx,
		applyConfig,
		client.FieldOwner(kube.ManagedBy),
		client.ForceOwnership,
	); applyErr != nil {
		if apierrors.HasStatusCause(applyErr, corev1.NamespaceTerminatingCause) {
			return apierrors.NewConflict(
				corev1.Resource("namespaces"),
				locoControllerV1.EnvironmentNamespace(a.namespacePrefix, spec.EnvironmentID),
				applyErr,
			)
		}
		return fmt.Errorf("failed to apply Placement: %w", applyErr)
	}
	slog.InfoContext(ctx, "applied Placement",
		"name", name,
		"namespace", locoControllerV1.EnvironmentNamespace(a.namespacePrefix, placement.EnvironmentID),
		"placement_id", placement.ID,
		"revision", placement.Revision,
	)
	return nil
}

func setEnvSecretRef(spec *locoControllerV1.PlacementSpec, placement Placement) error {
	var ref *locoControllerV1.EnvSecretRef
	if placement.EnvSecret != nil {
		ref = &locoControllerV1.EnvSecretRef{
			Name:     locoControllerV1.StagedEnvSecretName(placement.ID),
			Revision: placement.EnvSecret.Revision,
		}
	}
	if !spec.SetEnvSecretRef(ref) && ref != nil {
		return fmt.Errorf("%w: %w", ErrInvalidPayload, errNoTypeSpec)
	}
	return nil
}

func (a *Applier) deleteEnvSecret(ctx context.Context, secret *corev1.Secret) error {
	if secret == nil {
		return nil
	}
	err := a.client.Delete(
		ctx,
		secret,
		client.Preconditions{UID: &secret.UID, ResourceVersion: &secret.ResourceVersion},
	)
	if client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("failed to delete env Secret: %w", err)
	}
	return nil
}

func (a *Applier) writeEnvSecret(ctx context.Context, live livePlacement, placement Placement) error {
	secret := live.secret
	if secret == nil {
		secret = &corev1.Secret{}
		secret.Name = locoControllerV1.StagedEnvSecretName(placement.ID)
		secret.Namespace = a.namespace
	}
	revision := strconv.FormatInt(placement.EnvSecret.Revision, 10)
	secret.Labels = map[string]string{
		locoControllerV1.KeyPlacementID:       placement.ID,
		locolabels.LabelManagedBy:             kube.ManagedBy,
		locoControllerV1.KeyPlacementRevision: revision,
	}
	secret.Type = corev1.SecretTypeOpaque
	secret.Data = placement.EnvSecret.Data
	if live.secret == nil {
		if err := a.client.Create(ctx, secret); err != nil {
			return fmt.Errorf("failed to create env Secret: %w", err)
		}
	} else if err := a.client.Update(ctx, secret); err != nil {
		return fmt.Errorf("failed to update env Secret: %w", err)
	}
	slog.InfoContext(ctx, "wrote env Secret",
		"name", secret.Name,
		"namespace", a.namespace,
		"placement_id", placement.ID,
		"revision", placement.EnvSecret.Revision,
	)
	return nil
}

func placementApplyConfiguration(
	name, namespace, resourceVersion string,
	placement Placement,
	spec *locoControllerV1.PlacementSpec,
) (runtime.ApplyConfiguration, error) {
	spec.PlacementID = placement.ID
	specMap, err := runtime.DefaultUnstructuredConverter.ToUnstructured(spec)
	if err != nil {
		return nil, fmt.Errorf("%w: convert app_spec: %w", ErrInvalidPayload, err)
	}

	gvk := locoControllerV1.GroupVersion.WithKind(placementKind)
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvk)
	obj.SetName(name)
	obj.SetNamespace(namespace)
	obj.SetResourceVersion(resourceVersion)
	obj.SetLabels(map[string]string{
		locolabels.LabelResourceID:    spec.ResourceID,
		locolabels.LabelWorkspaceID:   spec.WorkspaceID,
		locolabels.LabelEnvironmentID: spec.EnvironmentID,
	})
	revision := strconv.FormatInt(placement.Revision, 10)
	annotations := map[string]string{
		locoControllerV1.KeyPlacementRevision: revision,
	}
	if placement.Traceparent != "" {
		annotations[locoControllerV1.KeyTraceparent] = placement.Traceparent
	}
	obj.SetAnnotations(annotations)
	setErr := unstructured.SetNestedField(obj.Object, specMap, "spec")
	if setErr != nil {
		return nil, fmt.Errorf("%w: set spec: %w", ErrInvalidPayload, setErr)
	}

	return client.ApplyConfigurationFromUnstructured(obj), nil
}

func (a *Applier) DeletePlacement(ctx context.Context, placement Placement) error {
	if placement.ResourceID == "" || placement.EnvironmentID == "" {
		return fmt.Errorf("%w: delete needs resource_id and environment_id", ErrInvalidPayload)
	}
	name := locoControllerV1.PlacementName(placement.ResourceID)

	pending := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		live := &locoControllerV1.Placement{}
		key := client.ObjectKey{
			Namespace: locoControllerV1.EnvironmentNamespace(a.namespacePrefix, placement.EnvironmentID),
			Name:      name,
		}
		if err := a.client.Get(ctx, key, live); err != nil {
			if client.IgnoreNotFound(err) == nil {
				return a.deleteStagedEnvSecret(ctx, placement)
			}
			return fmt.Errorf("failed to read Placement: %w", err)
		}

		storedID, storedRevision, ok := live.Placement()
		if !ok || storedID != placement.ID {
			slog.InfoContext(ctx, "Placement belongs to another placement, not deleting",
				"name", name,
				"placement_id", placement.ID,
				"owner_placement_id", storedID,
			)
			return a.deleteStagedEnvSecret(ctx, placement)
		}
		if storedRevision > placement.Revision {
			return fmt.Errorf("%w: have %d, got %d", ErrStaleRevision, storedRevision, placement.Revision)
		}

		if err := a.markDeleted(ctx, live, placement.Revision); err != nil {
			return err
		}
		if !live.DeletionTimestamp.IsZero() {
			pending = true
			return nil
		}
		precondition := client.Preconditions{UID: &live.UID, ResourceVersion: &live.ResourceVersion}
		if err := a.client.Delete(
			ctx,
			live,
			precondition,
			client.PropagationPolicy(metav1.DeletePropagationForeground),
		); err != nil {
			if client.IgnoreNotFound(err) == nil {
				return a.deleteStagedEnvSecret(ctx, placement)
			}
			return fmt.Errorf("failed to delete Placement: %w", err)
		}
		slog.InfoContext(
			ctx,
			"requested Placement deletion",
			"name",
			name,
			"namespace",
			live.Namespace,
			"placement_id",
			placement.ID,
		)
		// Keep the API's tombstone until cleanup cannot delete a replacement's objects.
		pending = true
		return nil
	})
	if err != nil {
		return err
	}
	if pending {
		return placementDeletionPending(name)
	}
	return nil
}

// markDeleted records on a volume that the API deleted it for good at the revision. Its backups are deleted only then.
func (a *Applier) markDeleted(ctx context.Context, app *locoControllerV1.Placement, revision int64) error {
	if app.Spec.Type != locoControllerV1.ResourceTypeVolume || app.DeletedForGood() {
		return nil
	}
	unmarked := client.MergeFromWithOptions(app.DeepCopy(), client.MergeFromWithOptimisticLock{})
	app.Annotations[locoControllerV1.KeyDeletedRevision] = strconv.FormatInt(revision, 10)
	if err := a.client.Patch(ctx, app, unmarked); err != nil {
		return fmt.Errorf("mark volume %s as deleted: %w", app.Name, err)
	}
	return nil
}

func placementDeletionPending(name string) error {
	return fmt.Errorf("Placement %s: %w", name, ErrPlacementDeleting)
}

func (a *Applier) ensureNamespace(ctx context.Context, spec *locoControllerV1.PlacementSpec) error {
	name := locoControllerV1.EnvironmentNamespace(a.namespacePrefix, spec.EnvironmentID)
	ns := &corev1.Namespace{}
	err := a.client.Get(ctx, client.ObjectKey{Name: name}, ns)
	if err == nil {
		if !ns.DeletionTimestamp.IsZero() {
			return apierrors.NewConflict(corev1.Resource("namespaces"), name, ErrPlacementDeleting)
		}
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("get environment namespace: %w", err)
	}
	ns.Name = name
	ns.Labels = locolabels.EnvironmentNamespaceLabels(spec.OrganizationID, spec.WorkspaceID, spec.EnvironmentID)
	if err = a.client.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create environment namespace: %w", err)
	}
	return nil
}

func (a *Applier) deleteStagedEnvSecret(ctx context.Context, placement Placement) error {
	var secret corev1.Secret
	key := client.ObjectKey{Namespace: a.namespace, Name: locoControllerV1.StagedEnvSecretName(placement.ID)}
	if err := a.client.Get(ctx, key, &secret); err != nil {
		return client.IgnoreNotFound(err)
	}
	revision, ok := locoControllerV1.EnvSecretRevision(secret.Labels)
	if ok && revision > placement.Revision {
		return ErrStaleRevision
	}
	return a.deleteEnvSecret(ctx, &secret)
}
