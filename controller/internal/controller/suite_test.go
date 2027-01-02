package controller

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	egv1a1 "github.com/envoyproxy/gateway/api/v1alpha1"
	"github.com/go-logr/logr"
	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v8/apis/volumesnapshot/v1"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	v1Gateway "sigs.k8s.io/gateway-api/apis/v1"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
	// +kubebuilder:scaffold:imports
)

var (
	ctx       context.Context
	cancel    context.CancelFunc
	testEnv   *envtest.Environment
	cfg       *rest.Config
	k8sClient client.Client
)

func TestControllers(t *testing.T) {
	RegisterFailHandler(Fail)

	RunSpecs(t, "Controller Suite")
}

var _ = BeforeSuite(func() {
	logf.SetLogger(
		logr.FromSlogHandler(slog.NewTextHandler(GinkgoWriter, &slog.HandlerOptions{Level: slog.LevelDebug})),
	)

	ctx, cancel = context.WithCancel(context.Background())

	Expect(locov1alpha1.AddToScheme(scheme.Scheme)).To(Succeed())
	Expect(v1Gateway.Install(scheme.Scheme)).To(Succeed())
	Expect(egv1a1.AddToScheme(scheme.Scheme)).To(Succeed())
	Expect(snapshotv1.AddToScheme(scheme.Scheme)).To(Succeed())

	// +kubebuilder:scaffold:scheme

	By("bootstrapping test environment")
	routeCRD := filepath.Join(
		moduleDir("sigs.k8s.io/gateway-api"), "config", "crd", "standard", "gateway.networking.k8s.io_httproutes.yaml",
	)
	policyCRD := filepath.Join(
		moduleDir("github.com/envoyproxy/gateway"), "charts", "gateway-helm", "charts", "crds", "crds", "generated",
		"gateway.envoyproxy.io_backendtrafficpolicies.yaml",
	)
	snapshotCRDs := filepath.Join(
		moduleDir("github.com/kubernetes-csi/external-snapshotter/client/v8"), "config", "crd",
	)
	testEnv = &envtest.Environment{
		CRDDirectoryPaths: []string{
			filepath.Join("..", "..", "..", "charts", "loco-worker", "files", "crds"), routeCRD, policyCRD,
			filepath.Join("testdata", "lvmnodes.yaml"),
			filepath.Join(snapshotCRDs, "snapshot.storage.k8s.io_volumesnapshotclasses.yaml"),
			filepath.Join(snapshotCRDs, "snapshot.storage.k8s.io_volumesnapshotcontents.yaml"),
			filepath.Join(snapshotCRDs, "snapshot.storage.k8s.io_volumesnapshots.yaml"),
		},
		ErrorIfCRDPathMissing: true,
	}

	if dir := firstEnvTestBinaryDir(); dir != "" {
		testEnv.BinaryAssetsDirectory = dir
	}

	var err error
	cfg, err = testEnv.Start()
	Expect(err).NotTo(HaveOccurred())
	Expect(cfg).NotTo(BeNil())

	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme.Scheme})
	Expect(err).NotTo(HaveOccurred())
	Expect(k8sClient).NotTo(BeNil())
})

var _ = AfterSuite(func() {
	By("tearing down the test environment")
	cancel()
	err := testEnv.Stop()
	Expect(err).NotTo(HaveOccurred())
})

// firstEnvTestBinaryDir finds the envtest assets `make setup-envtest` downloads, for runs
// without KUBEBUILDER_ASSETS.
func firstEnvTestBinaryDir() string {
	basePath := filepath.Join("..", "..", "bin", "k8s")
	entries, err := os.ReadDir(basePath)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.IsDir() {
			return filepath.Join(basePath, entry.Name())
		}
	}
	return ""
}

func moduleDir(path string) string {
	command := exec.CommandContext(ctx, "go", "list", "-m", "-f", "{{.Dir}}", path)
	dir, err := command.Output()
	Expect(err).NotTo(HaveOccurred())
	return strings.TrimSpace(string(dir))
}
