package install

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/transport/spdy"
	"k8s.io/streaming/pkg/httpstream"
)

const (
	kubeletCheckTimeout = time.Minute
	portForwardProtocol = "portforward.k8s.io"

	kubeletCertificatesHelp = "Sign them with that CA, or skip their verification with " +
		"metrics-server.args: [--kubelet-insecure-tls] in loco-worker.yaml"
)

// checkKubelets fails when a chart would install a metrics-server that can read no kubelet, because the cluster CA
// signed none of their serving certificates. One node whose certificate it cannot read, or finds signed, is enough to
// pass. It does nothing once the chart was installed.
func (c *Cluster) checkKubelets(ctx context.Context, step Step, objects []*unstructured.Unstructured) error {
	if !slices.ContainsFunc(objects, verifiesKubelets) {
		return nil
	}
	installed, err := c.finished(step)
	if err != nil || installed {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, kubeletCheckTimeout)
	defer cancel()
	nodes, err := c.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list the nodes: %w", err)
	}
	if len(nodes.Items) == 0 {
		return nil
	}
	pods, err := c.client.CoreV1().Pods("").
		List(ctx, metav1.ListOptions{FieldSelector: "spec.hostNetwork=true,status.phase=Running"})
	if err != nil {
		return fmt.Errorf("list the Pods on the nodes' network: %w", err)
	}
	// metrics-server trusts the CA its service account gets, which every namespace holds.
	authority, err := c.client.CoreV1().ConfigMaps(metav1.NamespaceDefault).
		Get(ctx, "kube-root-ca.crt", metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read the cluster CA: %w", err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(authority.Data["ca.crt"]))
	for _, node := range nodes.Items {
		index := slices.IndexFunc(pods.Items, func(pod corev1.Pod) bool { return pod.Spec.NodeName == node.Name })
		if index < 0 {
			return nil
		}
		chain, readErr := c.kubeletCertificates(
			ctx, &pods.Items[index], int(node.Status.DaemonEndpoints.KubeletEndpoint.Port))
		if readErr != nil || !unknownAuthority(chain, roots) {
			return ctx.Err()
		}
	}
	return errors.New("metrics-server would never become ready: it reads metrics from the kubelets, and the cluster " +
		"CA signed none of their serving certificates. " + kubeletCertificatesHelp)
}

// verifiesKubelets reports whether an object runs metrics-server with the cluster CA for kubelets.
func verifiesKubelets(object *unstructured.Unstructured) bool {
	if object.GetKind() != "Deployment" {
		return false
	}
	var deployment struct {
		Spec struct {
			Template corev1.PodTemplateSpec `json:"template"`
		} `json:"spec"`
	}
	if err := fromUnstructured(object.Object, &deployment); err != nil {
		return false
	}
	return slices.ContainsFunc(deployment.Spec.Template.Spec.Containers, func(container corev1.Container) bool {
		return container.Name == metricsServer && !slices.ContainsFunc(container.Args, func(arg string) bool {
			return strings.HasPrefix(arg, "--kubelet-insecure-tls") ||
				strings.HasPrefix(arg, "--kubelet-certificate-authority")
		})
	})
}

func unknownAuthority(chain []*x509.Certificate, roots *x509.CertPool) bool {
	intermediates := x509.NewCertPool()
	for _, certificate := range chain[1:] {
		intermediates.AddCert(certificate)
	}
	_, err := chain[0].Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates})
	_, unknown := errors.AsType[x509.UnknownAuthorityError](err)
	return unknown
}

// kubeletCertificates returns the certificates the kubelet on pod's node serves with. A Pod on its node's network
// reaches the kubelet at localhost, so a port-forward to it does too.
func (c *Cluster) kubeletCertificates(ctx context.Context, pod *corev1.Pod, port int) ([]*x509.Certificate, error) {
	transport, upgrader, err := spdy.RoundTripperFor(c.config)
	if err != nil {
		return nil, err
	}
	forward := c.client.CoreV1().RESTClient().Post().
		Resource("pods").Namespace(pod.Namespace).Name(pod.Name).SubResource("portforward").URL()
	connection, _, err := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, forward).
		Dial(portForwardProtocol)
	if err != nil {
		return nil, err
	}
	defer connection.Close()
	headers := http.Header{}
	headers.Set(corev1.PortHeader, strconv.Itoa(port))
	headers.Set(corev1.PortForwardRequestIDHeader, "0")
	headers.Set(corev1.StreamType, corev1.StreamTypeError)
	if _, err = connection.CreateStream(headers); err != nil {
		return nil, err
	}
	headers.Set(corev1.StreamType, corev1.StreamTypeData)
	stream, err := connection.CreateStream(headers)
	if err != nil {
		return nil, err
	}
	//nolint:gosec // The caller verifies the certificates this reads, and nothing is sent.
	client := tls.Client(streamConn{stream: stream}, &tls.Config{InsecureSkipVerify: true})
	if err = client.HandshakeContext(ctx); err != nil {
		return nil, err
	}
	return client.ConnectionState().PeerCertificates, nil
}

// streamConn is what a TLS handshake uses of a connection.
type streamConn struct {
	net.Conn

	stream httpstream.Stream
}

func (s streamConn) Read(data []byte) (int, error)  { return s.stream.Read(data) }
func (s streamConn) Write(data []byte) (int, error) { return s.stream.Write(data) }
func (s streamConn) Close() error                   { return s.stream.Reset() }
