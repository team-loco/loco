package install

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	certutil "k8s.io/client-go/util/cert"
	"k8s.io/streaming/pkg/httpstream"
	"k8s.io/streaming/pkg/httpstream/spdy"
)

// kubelet is a node's serving certificate, self-signed as kubeadm's kubelets sign theirs, and the CA that signed it.
type kubelet struct {
	certificate tls.Certificate
	authority   []byte
}

func newKubelet(t *testing.T) kubelet {
	t.Helper()
	certificate, key, err := certutil.GenerateSelfSignedCertKey("node", nil, nil)
	require.NoError(t, err)
	pair, err := tls.X509KeyPair(certificate, key)
	require.NoError(t, err)
	_, authority := pem.Decode(certificate)
	return kubelet{pair, authority}
}

// serve adds a node whose kubelet forwards ports as a real one does, and answers each with its certificate.
func (k kubelet) serve(t *testing.T, cluster *Cluster, name string) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if _, err := httpstream.Handshake(request, w, []string{portForwardProtocol}); err != nil {
			return
		}
		connection := spdy.NewResponseUpgrader().UpgradeResponse(w, request,
			func(stream httpstream.Stream, replied <-chan struct{}) error {
				if stream.Headers().Get(corev1.StreamType) != corev1.StreamTypeData {
					return nil
				}
				go func() {
					<-replied
					server := tls.Server(streamConn{stream: stream}, &tls.Config{
						Certificates: []tls.Certificate{k.certificate}, MinVersion: tls.VersionTLS13,
					})
					if err := server.HandshakeContext(request.Context()); err != nil {
						t.Logf("kubelet %s: %v", name, err)
					}
				}()
				return nil
			})
		if connection != nil {
			<-connection.CloseChan()
		}
	}))
	t.Cleanup(server.Close)
	addNode(t, cluster, name, "Linux", nil)
	nodes := cluster.client.CoreV1().Nodes()
	node, err := nodes.Get(t.Context(), name, metav1.GetOptions{})
	require.NoError(t, err)
	address, ok := server.Listener.Addr().(*net.TCPAddr)
	require.True(t, ok)
	node.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: address.IP.String()}}
	node.Status.DaemonEndpoints.KubeletEndpoint.Port = int32(address.Port)
	_, err = nodes.UpdateStatus(t.Context(), node, metav1.UpdateOptions{})
	require.NoError(t, err)
}

// runHostPod runs a Pod on node's network.
func runHostPod(t *testing.T, cluster *Cluster, node string) {
	t.Helper()
	pods := cluster.client.CoreV1().Pods(foreignSpace)
	pod, err := pods.Create(t.Context(), &corev1.Pod{
		Name: "proxy-" + node,
		Spec: corev1.PodSpec{
			NodeName: node, HostNetwork: true, Containers: []corev1.Container{{Name: "proxy", Image: "proxy"}},
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, pods.Delete(
			context.Background(), pod.Name, metav1.DeleteOptions{GracePeriodSeconds: new(int64(0))}))
	})
	pod.Status.Phase = corev1.PodRunning
	_, err = pods.UpdateStatus(t.Context(), pod, metav1.UpdateOptions{})
	require.NoError(t, err)
}

func TestCheckRefusesKubeletsTheClusterCADidNotSign(t *testing.T) {
	signed, unsigned := newKubelet(t), newKubelet(t)
	release := publish(t, firstVersion, nil)
	for _, test := range []struct {
		name     string
		kubelets []kubelet
		// unreadable leaves the last node without a Pod to read its kubelet through.
		unreadable    bool
		metricsServer map[string]any
		refused       bool
	}{
		{name: "none signed", kubelets: []kubelet{unsigned, unsigned}, refused: true},
		{name: "one signed", kubelets: []kubelet{unsigned, signed}},
		{name: "one unreadable", kubelets: []kubelet{unsigned, unsigned}, unreadable: true},
		{
			name: "verification skipped", kubelets: []kubelet{unsigned},
			metricsServer: map[string]any{"args": []any{"--kubelet-insecure-tls"}},
		},
		{
			name: "another CA", kubelets: []kubelet{unsigned},
			metricsServer: map[string]any{"args": []any{"--kubelet-certificate-authority=/ca.crt"}},
		},
		{
			name: "metrics-server disabled", kubelets: []kubelet{unsigned},
			metricsServer: map[string]any{enabledValue: false},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			cluster := connect(t)
			configs := cluster.client.CoreV1().ConfigMaps(metav1.NamespaceDefault)
			_, err := configs.Create(t.Context(), &corev1.ConfigMap{
				Name: "kube-root-ca.crt", Data: map[string]string{"ca.crt": string(signed.authority)},
			}, metav1.CreateOptions{})
			require.NoError(t, err)
			t.Cleanup(func() {
				require.NoError(t, configs.Delete(
					context.Background(), "kube-root-ca.crt", metav1.DeleteOptions{}))
			})
			for index, node := range test.kubelets {
				name := fmt.Sprintf("node-%d", index)
				node.serve(t, cluster, name)
				if !test.unreadable || index < len(test.kubelets)-1 {
					runHostPod(t, cluster, name)
				}
			}
			directory := worker()
			if test.metricsServer != nil {
				directory.Values[Worker][metricsServer] = test.metricsServer
			}

			err = cluster.Check(t.Context(), directory, release)

			if !test.refused {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "the cluster CA signed none of their serving certificates")
			require.ErrorContains(t, err, "metrics-server.args: [--kubelet-insecure-tls] in loco-worker.yaml")
		})
	}
}
