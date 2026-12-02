package controller

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var _ = Describe("Placement Controller", func() {
	Context("When reconciling a resource", func() {
		const resourceName = "test-resource"

		typeNamespacedName := types.NamespacedName{
			Name:      resourceName,
			Namespace: "default",
		}
		application := &locov1alpha1.Placement{}

		BeforeEach(func() {
			By("creating the custom resource for the Kind Placement")
			err := k8sClient.Get(ctx, typeNamespacedName, application)
			if err != nil && errors.IsNotFound(err) {
				resource := &locov1alpha1.Placement{
					Name:      resourceName,
					Namespace: "default",
					Spec: locov1alpha1.PlacementSpec{
						PlacementID:   testPlacementID,
						Disk:          testDisk,
						Type:          "SERVICE",
						ResourceID:    "1",
						WorkspaceID:   "1",
						EnvironmentID: "env-1",
						Region:        testRegion,
						ServiceSpec: &locov1alpha1.ServiceSpec{
							Deployment: &locov1alpha1.ServiceDeploymentSpec{
								Platform: testPlatform,
								Image:    "test:latest",
								Port:     new(int32(8080)),
								HealthCheck: &locov1alpha1.HealthCheckSpec{
									Path:               "/health",
									Interval:           10,
									Timeout:            5,
									FailThreshold:      3,
									StartupGracePeriod: 30,
								},
								Env: map[string]string{
									"ENV": "test",
								},
							},
							Resources: &locov1alpha1.ResourcesSpec{
								CPU:    testCPU,
								Memory: "128Mi",
								Replicas: locov1alpha1.ReplicasSpec{
									Min: 1,
									Max: 3,
								},
								Scalers: locov1alpha1.ScalersSpec{
									Enabled:   false,
									CPUTarget: 80,
								},
							},
							Routing: &locov1alpha1.RoutingSpec{
								HostName:    "test-app.example.com",
								PathPrefix:  "/",
								IdleTimeout: 300,
							},
							RestartPolicy:        testRestartPolicy,
							DeployTimeoutSeconds: testDeployTimeout,
						},
					},
				}
				Expect(ensureTestNamespace(ctx, k8sClient, resource)).To(Succeed())
				Expect(k8sClient.Create(ctx, resource)).To(Succeed())
				application = resource
			}
		})

		AfterEach(func() {
			resource := &locov1alpha1.Placement{}
			err := k8sClient.Get(ctx, typeNamespacedName, resource)
			Expect(err).NotTo(HaveOccurred())

			By("Cleanup the specific resource instance Placement")
			Expect(k8sClient.Delete(ctx, resource)).To(Succeed())
		})
		It("preserves replica counts through the Placement status schema", func() {
			application.Status.ReadyReplicas = 1
			application.Status.Rollout = &locov1alpha1.RolloutStatus{DesiredReplicas: 2}
			Expect(k8sClient.Status().Update(ctx, application)).To(Succeed())
			observed := &locov1alpha1.Placement{}
			Expect(k8sClient.Get(ctx, typeNamespacedName, observed)).To(Succeed())
			Expect(observed.Status.ReadyReplicas).To(Equal(int32(1)))
			Expect(observed.Status.Rollout.DesiredReplicas).To(Equal(int32(2)))
			observed.Status.ReadyReplicas = 0
			Expect(k8sClient.Status().Update(ctx, observed)).To(Succeed())
			Expect(k8sClient.Get(ctx, typeNamespacedName, observed)).To(Succeed())
			Expect(observed.Status.ReadyReplicas).To(BeZero())
			Expect(observed.Status.Rollout.DesiredReplicas).To(Equal(int32(2)))
		})
	})
})
