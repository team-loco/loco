package applier

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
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
	ErrInvalidPayload     = errors.New("invalid payload")
	ErrStaleRevision      = errors.New("revision is older than the one applied")
	errNoContainer        = errors.New("env secret needs a container spec")
	errEnvironmentChanged = errors.New("application environment cannot change within a placement")
	errPlacementDeleting  = errors.New("application cleanup is still in progress")
	errNoEnvironmentID    = errors.New("application has no environment id")
	errNoWorkspaceID      = errors.New("application has no workspace id")

	errEnvSecretRevision = errors.New("env secret revision differs from the apply revision")
)

// Applier handles applying Kubernetes resources.
type Applier struct {
	client          client.Client
	namespacePrefix string
	pullSecrets     *registrycred.Manager
	access          NamespaceAccess
}

// NamespaceAccess identifies the agent and the role it binds in environment namespaces.
type NamespaceAccess struct {
	Namespace      string
	ServiceAccount string
	SecretRole     string
}

// New creates a new Applier for the given cluster config.
func New(
	cfg *rest.Config,
	namespacePrefix string,
	pullSecrets *registrycred.Manager,
	access NamespaceAccess,
) (*Applier, error) {
	scheme, err := kube.NewScheme()
	if err != nil {
		return nil, err
	}

	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes client: %w", err)
	}

	return NewWithClient(c, namespacePrefix, pullSecrets, access), nil
}

// NewWithClient creates an Applier that writes through the given client.
func NewWithClient(
	c client.Client,
	namespacePrefix string,
	pullSecrets *registrycred.Manager,
	access NamespaceAccess,
) *Applier {
	return &Applier{client: c, namespacePrefix: namespacePrefix, pullSecrets: pullSecrets, access: access}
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
	secretName    string
	Application   []byte
	EnvSecret     *EnvSecret
	Traceparent   string
}

func (a *Applier) ApplyPlacement(ctx context.Context, placement Placement) error {
	var payload locoControllerV1.PlacementPayload
	if err := json.Unmarshal(placement.Application, &payload); err != nil {
		return fmt.Errorf("%w: unmarshal application: %w", ErrInvalidPayload, err)
	}
	if placement.ID == "" {
		return fmt.Errorf("%w: placement has no id", ErrInvalidPayload)
	}
	if placement.ResourceID == "" {
		return fmt.Errorf("%w: placement has no resource_id", ErrInvalidPayload)
	}
	if payload.AppSpec == nil {
		return fmt.Errorf("%w: application has no app_spec", ErrInvalidPayload)
	}
	if payload.AppSpec.EnvironmentID == "" {
		return fmt.Errorf("%w: %w", ErrInvalidPayload, errNoEnvironmentID)
	}
	if placement.EnvSecret != nil && placement.EnvSecret.Revision != placement.Revision {
		return fmt.Errorf("%w: %w: env secret %d, apply %d",
			ErrInvalidPayload, errEnvSecretRevision, placement.EnvSecret.Revision, placement.Revision)
	}
	placement.EnvironmentID = payload.AppSpec.EnvironmentID
	placement.secretName = locoControllerV1.PlacementEnvSecretName(payload.AppSpec, placement.Revision)
	if err := setEnvSecretRef(payload.AppSpec, placement); err != nil {
		return err
	}
	if err := a.ensurePullSecret(ctx, payload.AppSpec); err != nil {
		return err
	}

	name := locoControllerV1.PlacementName(placement.ResourceID)
	return retry.OnError(retry.DefaultRetry, isWriteRace, func() error {
		if err := a.ensureNamespace(ctx, payload.AppSpec); err != nil {
			return err
		}
		live, err := a.readPlacement(ctx, name, placement)
		if err != nil {
			return err
		}
		if live.application != nil && live.application.Spec.EnvironmentID != payload.AppSpec.EnvironmentID {
			return fmt.Errorf("%w: %w", ErrInvalidPayload, errEnvironmentChanged)
		}
		if placement.EnvSecret == nil {
			if applyErr := a.applyPlacement(ctx, name, live, placement, payload.AppSpec); applyErr != nil {
				return applyErr
			}
			return a.deleteEnvSecret(ctx, live)
		}
		if live.secretRevision == placement.Revision && live.ownsSecret() {
			return a.applyPlacement(ctx, name, live, placement, payload.AppSpec)
		}
		if live.application != nil {
			if writeErr := a.writeEnvSecret(ctx, live, placement); writeErr != nil {
				return writeErr
			}
			return a.applyPlacement(ctx, name, live, placement, payload.AppSpec)
		}
		if applyErr := a.applyPlacement(ctx, name, live, placement, payload.AppSpec); applyErr != nil {
			return applyErr
		}
		applied, getErr := a.getPlacement(ctx, name, placement.EnvironmentID)
		if getErr != nil {
			return getErr
		}
		live.application = applied
		return a.writeEnvSecret(ctx, live, placement)
	})
}

func (a *Applier) ensurePullSecret(ctx context.Context, spec *locoControllerV1.PlacementSpec) error {
	if a.pullSecrets == nil {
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
	application    *locoControllerV1.Placement
	secret         *corev1.Secret
	secretRevision int64
}

func (l livePlacement) ownsSecret() bool {
	if l.application == nil || l.secret == nil {
		return false
	}
	return slices.ContainsFunc(l.secret.OwnerReferences, func(owner metav1.OwnerReference) bool {
		return owner.UID == l.application.UID
	})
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
		live.application = app
		if app.Spec.PlacementID != "" && app.Spec.PlacementID != placement.ID {
			return live, placementDeletionPending(name)
		}
		storedID, storedRevision, ok := app.Placement()
		if ok && storedID == placement.ID && storedRevision > placement.Revision {
			return live, fmt.Errorf("%w: have %d, got %d", ErrStaleRevision, storedRevision, placement.Revision)
		}
	}
	secret := &corev1.Secret{}
	key := client.ObjectKey{
		Namespace: locoControllerV1.EnvironmentNamespace(a.namespacePrefix, placement.EnvironmentID),
		Name:      placement.secretName,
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
	if live.application != nil {
		resourceVersion = live.application.ResourceVersion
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
	container := spec.Container()
	if placement.EnvSecret == nil {
		if container != nil {
			container.EnvSecretRef = nil
		}
		return nil
	}
	if container == nil {
		return fmt.Errorf("%w: %w", ErrInvalidPayload, errNoContainer)
	}
	container.EnvSecretRef = &locoControllerV1.EnvSecretRef{
		Name:     locoControllerV1.PlacementEnvSecretName(spec, placement.Revision),
		Revision: placement.EnvSecret.Revision,
	}
	return nil
}

func (a *Applier) deleteEnvSecret(ctx context.Context, live livePlacement) error {
	if live.secret == nil || !live.ownsSecret() {
		return nil
	}
	stale := live.secret
	err := a.client.Delete(ctx, stale, client.Preconditions{UID: &stale.UID, ResourceVersion: &stale.ResourceVersion})
	if client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("failed to delete env Secret: %w", err)
	}
	return nil
}

func (a *Applier) writeEnvSecret(ctx context.Context, live livePlacement, placement Placement) error {
	secret := live.secret
	if secret == nil {
		secret = &corev1.Secret{}
		secret.Name = placement.secretName
		secret.Namespace = live.application.Namespace
	}
	revision := strconv.FormatInt(placement.EnvSecret.Revision, 10)
	secret.Labels = map[string]string{
		locoControllerV1.KeyPlacementID:       placement.ID,
		locolabels.LabelManagedBy:             locolabels.ControllerManagedBy,
		locolabels.LabelApp:                   locoControllerV1.PlacementName(placement.ResourceID),
		locoControllerV1.KeyPlacementRevision: revision,
	}
	secret.OwnerReferences = []metav1.OwnerReference{{
		APIVersion: locoControllerV1.GroupVersion.String(),
		Kind:       placementKind,
		Name:       live.application.Name,
		UID:        live.application.UID,
		Controller: new(true),
	}}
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
		"namespace", locoControllerV1.EnvironmentNamespace(a.namespacePrefix, placement.EnvironmentID),
		"placement_id", placement.ID,
		"revision", placement.EnvSecret.Revision,
	)
	return nil
}

// SweepEnvSecrets deletes the env Secrets whose placement has no Placement, or whose
// Placement does not reference them.
func (a *Applier) SweepEnvSecrets(ctx context.Context) error {
	secrets := &corev1.SecretList{}
	hasPlacement := client.HasLabels{locoControllerV1.KeyPlacementID}
	if err := a.client.List(ctx, secrets, hasPlacement); err != nil {
		return fmt.Errorf("failed to list env Secrets: %w", err)
	}
	apps := &locoControllerV1.PlacementList{}
	if err := a.client.List(ctx, apps); err != nil {
		return fmt.Errorf("failed to list Placements: %w", err)
	}
	referenced := make(map[client.ObjectKey]struct{}, len(apps.Items))
	for i := range apps.Items {
		if apps.Items[i].Spec.Type == locoControllerV1.ResourceTypeCron {
			continue
		}
		container := apps.Items[i].Spec.Container()
		if container != nil && container.EnvSecretRef != nil {
			referenced[client.ObjectKey{Namespace: apps.Items[i].Namespace, Name: container.EnvSecretRef.Name}] = struct{}{}
		}
	}
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		cronOwnsSecret := slices.ContainsFunc(apps.Items, func(app locoControllerV1.Placement) bool {
			return app.Spec.Type == locoControllerV1.ResourceTypeCron && app.Namespace == secret.Namespace &&
				metav1.IsControlledBy(secret, &app)
		})
		if cronOwnsSecret {
			continue
		}
		if _, ok := referenced[client.ObjectKeyFromObject(secret)]; ok {
			continue
		}
		precondition := client.Preconditions{UID: &secret.UID, ResourceVersion: &secret.ResourceVersion}
		err := a.client.Delete(ctx, secret, precondition)
		if client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("failed to delete orphaned env Secret %s: %w", secret.Name, err)
		}
		slog.InfoContext(ctx, "deleted orphaned env Secret", "name", secret.Name, "namespace", secret.Namespace)
	}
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

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		live := &locoControllerV1.Placement{}
		key := client.ObjectKey{
			Namespace: locoControllerV1.EnvironmentNamespace(a.namespacePrefix, placement.EnvironmentID),
			Name:      name,
		}
		if err := a.client.Get(ctx, key, live); err != nil {
			if client.IgnoreNotFound(err) == nil {
				return nil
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
			return nil
		}
		if storedRevision > placement.Revision {
			return fmt.Errorf("%w: have %d, got %d", ErrStaleRevision, storedRevision, placement.Revision)
		}

		if !live.DeletionTimestamp.IsZero() {
			return placementDeletionPending(name)
		}
		precondition := client.Preconditions{UID: &live.UID, ResourceVersion: &live.ResourceVersion}
		if err := a.client.Delete(ctx, live, precondition); err != nil {
			if client.IgnoreNotFound(err) == nil {
				return nil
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
		return placementDeletionPending(name)
	})
}

func placementDeletionPending(name string) error {
	resource := locoControllerV1.GroupVersion.WithResource("placements").GroupResource()
	return apierrors.NewConflict(resource, name, errPlacementDeleting)
}

func (a *Applier) ensureNamespace(ctx context.Context, spec *locoControllerV1.PlacementSpec) error {
	name := locoControllerV1.EnvironmentNamespace(a.namespacePrefix, spec.EnvironmentID)
	ns := &corev1.Namespace{}
	err := a.client.Get(ctx, client.ObjectKey{Name: name}, ns)
	if err == nil {
		if !ns.DeletionTimestamp.IsZero() {
			return apierrors.NewConflict(corev1.Resource("namespaces"), name, errPlacementDeleting)
		}
		return a.ensureSecretAccess(ctx, name)
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("get environment namespace: %w", err)
	}
	ns.Name = name
	ns.Labels = locolabels.EnvironmentNamespaceLabels(spec.OrganizationID, spec.WorkspaceID, spec.EnvironmentID)
	if err = a.client.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create environment namespace: %w", err)
	}
	return a.ensureSecretAccess(ctx, name)
}

func (a *Applier) ensureSecretAccess(ctx context.Context, namespace string) error {
	binding := &rbacv1.RoleBinding{
		Name: a.access.SecretRole, Namespace: namespace,
		Labels:  map[string]string{locolabels.LabelManagedBy: kube.ManagedBy},
		RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: a.access.SecretRole},
		Subjects: []rbacv1.Subject{
			{Kind: "ServiceAccount", Namespace: a.access.Namespace, Name: a.access.ServiceAccount},
		},
	}
	if err := a.client.Create(ctx, binding); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create environment Secret RoleBinding: %w", err)
	}
	return nil
}
