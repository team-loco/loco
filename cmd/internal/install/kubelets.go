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

	"golang.org/x/sync/errgroup"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/transport/spdy"
	"k8s.io/streaming/pkg/httpstream"
)

const (
	metricsAPI = "v1beta1.metrics.k8s.io"

	// kubeletReadTimeout bounds reading one kubelet's certificate, and kubeletReads how many are read at once.
	kubeletReadTimeout  = 5 * time.Second
	kubeletReads        = 16
	portForwardProtocol = "portforward.k8s.io"

	kubeletCertificatesHelp = "Sign them with that CA, or skip their verification with " +
		"metrics-server.args: [--kubelet-insecure-tls] in loco-worker.yaml"
)

// errUsableKubelet stops reading kubelets: metrics-server may be able to read this one.
var errUsableKubelet = errors.New("a kubelet's certificate is signed or cannot be read")

// checkKubelets fails when a chart would install a metrics-server that can read no kubelet, because the cluster CA
// signed none of their serving certificates. It passes when the cluster's metrics API already works, and when it
// cannot read every certificate.
func (c *Cluster) checkKubelets(ctx context.Context, objects []*unstructured.Unstructured) error {
	if !slices.ContainsFunc(objects, verifiesKubelets) {
		return nil
	}
	service, err := c.dynamic.Resource(apiServiceResource).Get(ctx, metricsAPI, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("read APIService %s: %w", metricsAPI, err)
	}
	if err == nil {
		if works, readErr := conditionTrue(service, "Available"); readErr != nil || works {
			return readErr
		}
	}
	unsigned, err := c.kubeletsUnsigned(ctx)
	if apierrors.IsForbidden(err) || (err == nil && !unsigned) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("metrics-server would never become ready: it reads metrics from the kubelets, and the cluster " +
		"CA signed none of their serving certificates. " + kubeletCertificatesHelp)
}

// kubeletsUnsigned reports whether it read the certificate of every kubelet and the cluster CA signed none.
func (c *Cluster) kubeletsUnsigned(ctx context.Context) (bool, error) {
	nodes, err := c.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, fmt.Errorf("list the nodes: %w", err)
	}
	if len(nodes.Items) == 0 {
		return false, nil
	}
	pods, err := c.client.CoreV1().Pods("").
		List(ctx, metav1.ListOptions{FieldSelector: "spec.hostNetwork=true,status.phase=Running"})
	if err != nil {
		return false, fmt.Errorf("list the Pods on the nodes' network: %w", err)
	}
	hostPods := map[string]*corev1.Pod{}
	for index, pod := range pods.Items {
		hostPods[pod.Spec.NodeName] = &pods.Items[index]
	}
	// metrics-server trusts the CA its service account gets, which every namespace holds.
	authority, err := c.client.CoreV1().ConfigMaps(metav1.NamespaceDefault).
		Get(ctx, "kube-root-ca.crt", metav1.GetOptions{})
	if err != nil {
		return false, fmt.Errorf("read the cluster CA: %w", err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(authority.Data["ca.crt"]))
	reads, reading := errgroup.WithContext(ctx)
	reads.SetLimit(kubeletReads)
	for _, node := range nodes.Items {
		reads.Go(func() error {
			pod, port := hostPods[node.Name], int(node.Status.DaemonEndpoints.KubeletEndpoint.Port)
			if pod == nil {
				return errUsableKubelet
			}
			chain, readErr := c.kubeletCertificates(reading, pod, port)
			if readErr != nil || !unknownAuthority(chain, roots) {
				return errUsableKubelet
			}
			return nil
		})
	}
	unsigned := reads.Wait() == nil
	return unsigned, ctx.Err()
}

// verifiesKubelets reports whether an object runs metrics-server with the cluster CA for kubelets.
func verifiesKubelets(object *unstructured.Unstructured) bool {
	var deployment appsv1.Deployment
	if object.GetKind() != "Deployment" || fromUnstructured(object.Object, &deployment) != nil {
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

// kubeletCertificates returns the certificates the kubelet on pod's node serves with.
func (c *Cluster) kubeletCertificates(ctx context.Context, pod *corev1.Pod, port int) ([]*x509.Certificate, error) {
	ctx, cancel := context.WithTimeout(ctx, kubeletReadTimeout)
	defer cancel()
	type result struct {
		chain []*x509.Certificate
		err   error
	}
	// A SPDY upgrade waits for its response without regard to the request's context.
	read := make(chan result, 1)
	go func() {
		chain, err := c.forwardedCertificates(ctx, pod, port)
		read <- result{chain, err}
	}()
	select {
	case done := <-read:
		return done.chain, done.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// forwardedCertificates returns the certificates served on a port of localhost in pod. A Pod on its node's network
// reaches the kubelet there.
func (c *Cluster) forwardedCertificates(ctx context.Context, pod *corev1.Pod, port int) ([]*x509.Certificate, error) {
	transport, upgrader, err := spdy.RoundTripperFor(c.config)
	if err != nil {
		return nil, err
	}
	forward := c.client.CoreV1().RESTClient().Post().
		Resource("pods").Namespace(pod.Namespace).Name(pod.Name).SubResource("portforward").URL()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, forward.String(), http.NoBody)
	if err != nil {
		return nil, err
	}
	connection, _, err := spdy.Negotiate(upgrader, &http.Client{Transport: transport}, request, portForwardProtocol)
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
