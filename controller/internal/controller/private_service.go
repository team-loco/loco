package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/team-loco/loco/controller/internal/managed"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	componentPrivateService       = "private-service"
	privateServicePortName        = "tcp"
	privateServiceDefaultPortName = "default"
)

var (
	errInvalidPrivateServiceName  = errors.New("resource slug is not a valid logical service name")
	errPrivateServiceCollision    = errors.New("private service name is already in use by another owner")
	errPrivateServiceOwnerMissing = errors.New("private service requires a Placement UID")
	errPrivateServiceType         = errors.New("owned private service must have type ClusterIP")
)

func ownsPrivateService(app *locov1alpha1.Placement, svc *corev1.Service) bool {
	return svc.Labels[managed.LabelComponent] == componentPrivateService && ownedByPlacement(app, svc)
}

func (r *PlacementReconciler) ensurePrivateService(ctx context.Context, app *locov1alpha1.Placement) error {
	name := locov1alpha1.PrivateServiceName(app.Spec.Slug)
	if name == "" {
		return fmt.Errorf("%w: %q", errInvalidPrivateServiceName, app.Spec.Slug)
	}
	if app.UID == "" {
		return errPrivateServiceOwnerMissing
	}
	if app.Spec.ServiceSpec.Deployment.Port == nil {
		return r.prunePrivateServices(ctx, app, "")
	}
	namespace := app.Namespace
	port := *app.Spec.ServiceSpec.Deployment.Port
	targetPort := intstr.FromString(applicationPortName)
	ports := []corev1.ServicePort{
		{Name: privateServiceDefaultPortName, Protocol: corev1.ProtocolTCP, Port: servicePort, TargetPort: targetPort},
	}
	if port != servicePort {
		ports = append(
			ports,
			corev1.ServicePort{
				Name:       privateServicePortName,
				Protocol:   corev1.ProtocolTCP,
				Port:       port,
				TargetPort: targetPort,
			},
		)
	}
	desired := &corev1.Service{Name: name, Namespace: namespace,
		Labels: map[string]string{
			locolabels.LabelManagedBy: locolabels.ControllerManagedBy,
			managed.LabelComponent:    componentPrivateService,
		},
		OwnerReferences: []metav1.OwnerReference{
			*metav1.NewControllerRef(app, locov1alpha1.GroupVersion.WithKind("Placement")),
		},
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeClusterIP,
			Selector: map[string]string{labelApp: locov1alpha1.PlacementName(app.Spec.ResourceID)},
			Ports:    ports,
		},
	}
	current := &corev1.Service{}
	key := client.ObjectKeyFromObject(desired)
	err := r.Get(ctx, key, current)
	if apierrors.IsNotFound(err) {
		err = r.Create(ctx, desired)
		if !apierrors.IsAlreadyExists(err) {
			if err != nil {
				return fmt.Errorf("create private service %s: %w", key, err)
			}
			return r.prunePrivateServices(ctx, app, name)
		}
		// The cache lags the Service, or holds no copy because it lacks the managed label.
		err = r.APIReader.Get(ctx, key, current)
	}
	if err != nil {
		return fmt.Errorf("get private service %s: %w", key, err)
	}
	if !ownsPrivateService(app, current) {
		return fmt.Errorf("%w: %s", errPrivateServiceCollision, key)
	}
	if current.Spec.Type != corev1.ServiceTypeClusterIP {
		return fmt.Errorf("%w: %s", errPrivateServiceType, key)
	}
	if !equality.Semantic.DeepEqual(current.Spec.Selector, desired.Spec.Selector) ||
		!equality.Semantic.DeepEqual(current.Spec.Ports, desired.Spec.Ports) {
		current.Spec.Selector = desired.Spec.Selector
		current.Spec.Ports = desired.Spec.Ports
		if updateErr := r.Update(ctx, current); updateErr != nil {
			return cacheBehind(fmt.Errorf("update private service %s: %w", key, updateErr))
		}
	}
	return r.prunePrivateServices(ctx, app, name)
}

func (r *PlacementReconciler) prunePrivateServices(
	ctx context.Context,
	app *locov1alpha1.Placement,
	keep string,
) error {
	if app.UID == "" {
		return nil
	}
	selector := client.MatchingLabels{
		managed.LabelComponent: componentPrivateService,
	}
	prunable := func(list *corev1.ServiceList) bool {
		return slices.ContainsFunc(list.Items, func(svc corev1.Service) bool {
			return svc.Name != keep && ownsPrivateService(app, &svc)
		})
	}
	list := &corev1.ServiceList{}
	if err := r.List(ctx, list, client.InNamespace(app.Namespace), selector); err != nil {
		return fmt.Errorf("list cached private services: %w", err)
	}
	if !prunable(list) {
		return nil
	}
	// A delete acts on the live list, never on a cached copy that may be out of date.
	if err := r.APIReader.List(ctx, list, client.InNamespace(app.Namespace), selector); err != nil {
		return fmt.Errorf("list private services: %w", err)
	}
	for i := range list.Items {
		svc := &list.Items[i]
		if svc.Name == keep || !ownsPrivateService(app, svc) {
			continue
		}
		preconditions := client.Preconditions{UID: &svc.UID, ResourceVersion: &svc.ResourceVersion}
		if err := r.Delete(ctx, svc, preconditions); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete private service %s: %w", svc.Name, err)
		}
	}
	return nil
}
