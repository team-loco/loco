package controller

import (
	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ownedByPlacement excludes children belonging to a replacement or another namespace.
func ownedByPlacement(app *locov1alpha1.Placement, obj client.Object) bool {
	return app.UID != "" && obj.GetNamespace() == app.Namespace && metav1.IsControlledBy(obj, app)
}
