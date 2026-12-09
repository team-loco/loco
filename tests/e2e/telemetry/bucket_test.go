package telemetry

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	"github.com/team-loco/loco/k8sapi/v1alpha1"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const (
	bucket = "files"
	// linkedKey is the object the API links and deletes.
	linkedKey    = "top.txt"
	bucketClient = "e2e-bucket-client"
	// bucketReadyTimeout covers the volume, RustFS's first start and the controller's setup.
	bucketReadyTimeout = 5 * time.Minute
	// tmpExpiryDays is the expiry rule every test bucket holds for tmp/.
	tmpExpiryDays = 7
	// emptyPayload is the SHA-256 of an empty request body.
	// bucketLogPage is the most log entries the e2e API returns in one page.
	bucketLogPage = 1000
	emptyPayload  = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

var (
	errBucketNotReady = errors.New("the bucket is not ready")
	errBucketRemains  = errors.New("the bucket's objects remain")
	errNoServicePod   = errors.New("no running pod of the service")
	errOldKeys        = errors.New("the client still holds the old keys")
	errNotForbidden   = errors.New("want 403")
	errSignatureInLog = errors.New("a log entry holds the signed URL's signature")
	errNoDownloadLog  = errors.New("no access log of the signed download")
	errNoRequestCount = errors.New("no request count of the bucket's server")
	errNoTraffic      = errors.New("the gateway reports no traffic of the bucket")
)

// clientScript puts, gets, lists and deletes an object through the endpoint the service's
// bucket outputs name, path-style, signed with its keys.
const clientScript = `printf '%s\n' "$E2E_GATEWAY_CA" > /tmp/e2e-ca.pem
s3() {
  curl -sS --cacert /tmp/e2e-ca.pem --aws-sigv4 "aws:amz:$S3_REGION:s3" \
    --user "$S3_ACCESS_KEY_ID:$S3_SECRET_ACCESS_KEY" "$@"
}
object="$S3_ENDPOINT/$S3_BUCKET/e2e/$E2E_KEY"
s3 --fail-with-body -X PUT --data-binary "$E2E_KEY" "$object"
[ "$(s3 --fail-with-body "$object")" = "$E2E_KEY" ]
s3 --fail-with-body "$S3_ENDPOINT/$S3_BUCKET?list-type=2&prefix=e2e/" | grep -q "<Key>e2e/$E2E_KEY</Key>"
s3 --fail-with-body -X DELETE "$object"
[ "$(s3 -o /dev/null -w '%{http_code}' "$object")" = 404 ]
echo ok`

// TestABucketServesTheServiceThatReadsItsOutputs checks a deployed bucket serves the service that
// reads its outputs through its public endpoint, holds its expiry rule, refuses its keys anything
// but objects, keeps old keys working after a rotation, is unreachable from outside its workspace,
// and leaves nothing behind once deleted.
func TestABucketServesTheServiceThatReadsItsOutputs(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	dir := t.TempDir()
	started := time.Now()
	platform.WriteLocoFile(t, dir, bucketFile(t, "1", true))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	bucketID := w.ResourceID(t, bucket)
	clientID := w.ResourceID(t, bucketClient)

	other := w.NewWorkspace(t, "e2e-bucket-other")
	otherDir := t.TempDir()
	platform.WriteLocoFile(t, otherDir, locofile.File{Partial: "other", Services: map[string]locofile.Service{
		"other": platform.ImageService(p.PublicImage),
	}})
	other.MustLoco(t, otherDir, "deploy", "--yes", "--wait")

	waitBucketReady(t, w, bucketID)
	t.Logf("bucket ready %s after the deploy started", time.Since(started).Round(time.Second))
	outputs := bucketOutputs(t, w, dir)

	t.Run("the service reaches the bucket through its outputs", func(t *testing.T) {
		runClient(t, w, clientID, "")
	})

	t.Run("the bucket holds its expiry rule", func(t *testing.T) {
		root := rootClient(t, w, bucketID, outputs)
		lifecycle, err := root.GetBucketLifecycleConfiguration(t.Context(),
			&s3.GetBucketLifecycleConfigurationInput{Bucket: aws.String(outputs["S3_BUCKET"])})
		if err != nil {
			t.Fatal(err)
		}
		rules := lifecycle.Rules
		if len(rules) != 1 || aws.ToString(rules[0].Filter.Prefix) != "tmp/" ||
			aws.ToInt32(rules[0].Expiration.Days) != tmpExpiryDays {
			t.Errorf("lifecycle rules = %+v, want tmp/ after %d days", rules, tmpExpiryDays)
		}
	})

	t.Run("the keys reach objects only", func(t *testing.T) {
		keys := s3Client(t, outputs, outputs["S3_ACCESS_KEY_ID"], outputs["S3_SECRET_ACCESS_KEY"])
		name := aws.String(outputs["S3_BUCKET"])
		for call, err := range map[string]error{
			"CreateBucket": func() error {
				_, err := keys.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String("e2e-another")})
				return err
			}(),
			"DeleteBucket": func() error {
				_, err := keys.DeleteBucket(t.Context(), &s3.DeleteBucketInput{Bucket: name})
				return err
			}(),
			"GetBucketLifecycleConfiguration": func() error {
				_, err := keys.GetBucketLifecycleConfiguration(t.Context(),
					&s3.GetBucketLifecycleConfigurationInput{Bucket: name})
				return err
			}(),
			"PutBucketLifecycleConfiguration": func() error {
				_, err := keys.PutBucketLifecycleConfiguration(t.Context(), &s3.PutBucketLifecycleConfigurationInput{
					Bucket: name,
					LifecycleConfiguration: &s3types.BucketLifecycleConfiguration{Rules: []s3types.LifecycleRule{{
						ID: aws.String("e2e"), Status: s3types.ExpirationStatusEnabled,
						Filter:     &s3types.LifecycleRuleFilter{Prefix: aws.String("")},
						Expiration: &s3types.LifecycleExpiration{Days: aws.Int32(1)},
					}}},
				})
				return err
			}(),
		} {
			if !isForbidden(err) {
				t.Errorf("%s with the application keys: %v, %v", call, err, errNotForbidden)
			}
		}
		status := adminStatus(t, outputs, outputs["S3_ACCESS_KEY_ID"], outputs["S3_SECRET_ACCESS_KEY"])
		if status != http.StatusForbidden {
			t.Errorf("the admin API with the application keys: HTTP %d, %v", status, errNotForbidden)
		}
		root := rootKeys(t, w, bucketID)
		if status := adminStatus(t, outputs, root[0], root[1]); status != http.StatusOK {
			t.Errorf("the admin API with the root keys: HTTP %d, want 200", status)
		}
	})

	t.Run("only the bucket's environment reaches its server", func(t *testing.T) {
		server := fmt.Sprintf("http://%s.%s.svc/health", v1alpha1.PlacementName(bucketID), w.Namespace)
		if !reachesServer(t, w.Namespace, runningPod(t, w.Namespace, clientID), server) {
			t.Error("a pod of the bucket's environment cannot reach its server")
		}
		stranger := runningPod(t, other.Namespace, other.ResourceID(t, "other"))
		if reachesServer(t, other.Namespace, stranger, server) {
			t.Error("a pod of another workspace reaches the bucket's server")
		}
		open := "e2e-bucket-open-" + platform.RandomHex(4)
		p.MustKubectl(t, "create", "namespace", open)
		p.DeleteOnCleanup(t, "namespace", open)
		p.StartPod(t, platform.ProbePod{Namespace: open, Name: "e2e-bucket-open", Image: p.WorkerImage})
		p.MustKubectl(t, "-n", open, "wait", "--for=condition=Ready", "pod/e2e-bucket-open", "--timeout=2m")
		if reachesServer(t, open, "e2e-bucket-open", server) {
			t.Error("a pod of a namespace without policies reaches the bucket's server")
		}
	})

	t.Run("rotated keys work at once and old keys until they expire", func(t *testing.T) {
		w.MustLoco(t, dir, "resource", "rotate-keys", bucket, "--yes")
		rotated := bucketOutputs(t, w, dir)
		if rotated["S3_ACCESS_KEY_ID"] == outputs["S3_ACCESS_KEY_ID"] {
			t.Fatal("rotating kept the access key")
		}
		fresh := s3Client(t, rotated, rotated["S3_ACCESS_KEY_ID"], rotated["S3_SECRET_ACCESS_KEY"])
		platform.Eventually(t, bucketReadyTimeout, "the rotated keys to list the bucket",
			func(ctx context.Context) error {
				_, err := fresh.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(rotated["S3_BUCKET"])})
				return err
			})
		old := s3Client(t, outputs, outputs["S3_ACCESS_KEY_ID"], outputs["S3_SECRET_ACCESS_KEY"])
		if _, err := old.ListObjectsV2(t.Context(),
			&s3.ListObjectsV2Input{Bucket: aws.String(outputs["S3_BUCKET"])}); err != nil {
			t.Errorf("the old keys after rotating: %v", err)
		}
		platform.WriteLocoFile(t, dir, bucketFile(t, "2", true))
		w.MustLoco(t, dir, "deploy", "--yes", "--wait")
		runClient(t, w, clientID, rotated["S3_ACCESS_KEY_ID"])
	})

	t.Run("deleting the bucket removes it and everything named after it", func(t *testing.T) {
		keys := s3Client(t, outputs, outputs["S3_ACCESS_KEY_ID"], outputs["S3_SECRET_ACCESS_KEY"])
		platform.WriteLocoFile(t, dir, bucketFile(t, "3", false))
		w.MustLoco(t, dir, "deploy", "--yes", "--wait", "--confirm-destructive")
		platform.Eventually(t, bucketReadyTimeout, "the bucket and its objects to be deleted",
			func(ctx context.Context) error {
				if _, err := w.Resource(ctx, bucket); !platform.IsNotFound(err) {
					return fmt.Errorf("%w: get resource: %w", errBucketRemains, err)
				}
				objects, err := p.Kubectl(ctx, "-n", w.Namespace, "get", "statefulsets,pvc,secrets,services",
					"-o", "name")
				if err != nil {
					return err
				}
				if strings.Contains(objects, bucketID) {
					return fmt.Errorf("%w:\n%s", errBucketRemains, objects)
				}
				if _, err := keys.ListObjectsV2(ctx,
					&s3.ListObjectsV2Input{Bucket: aws.String(outputs["S3_BUCKET"])}); err == nil {
					return fmt.Errorf("%w: its endpoint still lists objects", errBucketRemains)
				}
				return nil
			})
	})
}

// TestTheAPIBrowsesABucketAndKeepsSignedURLsOutOfTelemetry checks the object RPCs list, link and
// delete a bucket's objects, that a link downloads without credentials and its signature reaches
// no log, and that the bucket's request metrics reach QueryMetrics and QueryRequestMetrics.
func TestTheAPIBrowsesABucketAndKeepsSignedURLsOutOfTelemetry(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	dir := t.TempDir()
	started := time.Now()
	file := locofile.File{Partial: bucket, Buckets: map[string]locofile.Bucket{bucket: bucketSpec()}}
	platform.WriteLocoFile(t, dir, file)
	w.MustLoco(t, dir, "deploy", "--yes")
	bucketID := w.ResourceID(t, bucket)
	waitBucketReady(t, w, bucketID)
	t.Logf("bucket ready %s after the deploy started", time.Since(started).Round(time.Second))
	outputs := bucketOutputs(t, w, dir)
	keys := s3Client(t, outputs, outputs["S3_ACCESS_KEY_ID"], outputs["S3_SECRET_ACCESS_KEY"])
	marker := platform.RandomHex(8)
	for _, key := range []string{linkedKey, "docs/a.txt", "docs/2026/b.txt"} {
		if _, err := keys.PutObject(t.Context(), &s3.PutObjectInput{
			Bucket: aws.String(outputs["S3_BUCKET"]), Key: aws.String(key), Body: strings.NewReader(marker),
		}); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	t.Run("ListBucketObjects lists one folder at a time", func(t *testing.T) {
		for prefix, want := range map[string][2][]string{
			"":      {{"docs/"}, {linkedKey}},
			"docs/": {{"docs/2026/"}, {"docs/a.txt"}},
		} {
			folders, objects := listObjects(t, bucketID, w.EnvironmentID, prefix)
			if !slices.Equal(folders, want[0]) || !slices.Equal(objects, want[1]) {
				t.Errorf("prefix %q: folders %v, objects %v, want %v", prefix, folders, objects, want)
			}
		}
	})

	var signature string
	t.Run("GetBucketObjectURL links a download that needs no credentials", func(t *testing.T) {
		link, err := p.User.Resource.GetBucketObjectURL(t.Context(), &resourcev1.GetBucketObjectURLRequest{
			ResourceId: bucketID, EnvironmentId: w.EnvironmentID, Key: linkedKey,
		})
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := url.Parse(link.GetUrl())
		if err != nil {
			t.Fatal(err)
		}
		signature = parsed.Query().Get("X-Amz-Signature")
		if signature == "" {
			t.Fatalf("link %s carries no signature", parsed.Redacted())
		}
		status, body := download(t, link.GetUrl())
		if status != http.StatusOK || body != marker {
			t.Errorf("the link: HTTP %d %q, want 200 %q", status, body, marker)
		}
		parsed.RawQuery = ""
		if status, _ := download(t, parsed.String()); status != http.StatusForbidden {
			t.Errorf("the object without the link's signature: HTTP %d, want 403", status)
		}
	})

	t.Run("DeleteBucketObject deletes one object", func(t *testing.T) {
		if _, err := p.User.Resource.DeleteBucketObject(t.Context(), &resourcev1.DeleteBucketObjectRequest{
			ResourceId: bucketID, EnvironmentId: w.EnvironmentID, Key: linkedKey,
		}); err != nil {
			t.Fatal(err)
		}
		if _, objects := listObjects(t, bucketID, w.EnvironmentID, ""); len(objects) != 0 {
			t.Errorf("objects after the delete: %v", objects)
		}
		_, err := p.User.Resource.GetBucketObjectURL(t.Context(), &resourcev1.GetBucketObjectURLRequest{
			ResourceId: bucketID, EnvironmentId: w.EnvironmentID, Key: linkedKey,
		})
		if !platform.IsNotFound(err) {
			t.Errorf("linking the deleted object: %v, want not found", err)
		}
	})

	t.Run("the signed download's signature reaches no log", func(t *testing.T) {
		if signature == "" {
			t.Skip("no signed link")
		}
		platform.Eventually(t, telemetryTimeout, "the access log of the signed download",
			func(ctx context.Context) error {
				return signedDownloadLogged(ctx, w, bucketID, started, signature)
			})
	})

	t.Run("the bucket's requests reach its metrics", func(t *testing.T) {
		platform.Eventually(t, telemetryTimeout, "the bucket's request metrics", func(ctx context.Context) error {
			return bucketTraffic(ctx, w, bucketID, started)
		})
	})
}

// bucketSpec is a bucket in the run's region that expires tmp/ after tmpExpiryDays.
func bucketSpec() locofile.Bucket {
	return locofile.Bucket{
		Region: p.Region,
		Expire: []locofile.BucketExpiryRule{{Folder: "tmp/", Days: tmpExpiryDays}},
	}
}

// bucketFile is the bucket, when withBucket, and a client service that reads its outputs; round
// changes the service so each round deploys it again.
func bucketFile(t *testing.T, round string, withBucket bool) locofile.File {
	t.Helper()
	service := platform.ImageService(p.PublicImage)
	service.Env = map[string]string{"E2E_ROUND": round}
	file := locofile.File{Partial: bucketClient, Services: map[string]locofile.Service{bucketClient: service}}
	if !withBucket {
		return file
	}
	for _, key := range []string{"S3_ENDPOINT", "S3_REGION", "S3_BUCKET", "S3_ACCESS_KEY_ID", "S3_SECRET_ACCESS_KEY"} {
		service.Env[key] = "${{ " + bucket + "." + key + " }}"
	}
	service.Env["E2E_GATEWAY_CA"] = p.GatewayCA(t)
	file.Buckets = map[string]locofile.Bucket{bucket: bucketSpec()}
	return file
}

// waitBucketReady waits for the bucket to be healthy in the workspace's environment.
func waitBucketReady(t *testing.T, w *platform.Workspace, bucketID string) {
	t.Helper()
	platform.Eventually(t, bucketReadyTimeout, "the bucket to be ready", func(ctx context.Context) error {
		resource, err := p.User.Resource.GetResource(ctx, &resourcev1.GetResourceRequest{
			Key: &resourcev1.GetResourceRequest_ResourceId{ResourceId: bucketID},
		})
		if err != nil {
			return err
		}
		for _, status := range resource.GetResource().GetEnvironmentStatuses() {
			if status.GetEnvironmentId() == w.EnvironmentID &&
				status.GetStatus() == resourcev1.ResourceStatus_RESOURCE_STATUS_HEALTHY {
				return nil
			}
		}
		return fmt.Errorf("%w: %v", errBucketNotReady, resource.GetResource().GetEnvironmentStatuses())
	})
}

// bucketOutputs reads the bucket's outputs with its secret key through loco resource outputs.
func bucketOutputs(t *testing.T, w *platform.Workspace, dir string) map[string]string {
	t.Helper()
	printed := w.MustLoco(t, dir, "resource", "outputs", bucket, "--reveal")
	outputs := map[string]string{}
	for line := range strings.Lines(printed.Stdout) {
		if key, value, found := strings.Cut(strings.TrimSpace(line), "="); found {
			outputs[key] = value
		}
	}
	for _, key := range []string{"S3_ENDPOINT", "S3_REGION", "S3_BUCKET", "S3_ACCESS_KEY_ID", "S3_SECRET_ACCESS_KEY"} {
		if outputs[key] == "" {
			t.Fatalf("loco resource outputs --reveal printed no %s:\n%s", key, printed.Output())
		}
	}
	return outputs
}

// runClient runs clientScript in the client service's pod, once its pod holds accessKey when set.
func runClient(t *testing.T, w *platform.Workspace, clientID, accessKey string) {
	t.Helper()
	platform.Eventually(t, bucketReadyTimeout, "the client service to use the bucket", func(ctx context.Context) error {
		pod, err := servicePod(ctx, w.Namespace, clientID)
		if err != nil {
			return err
		}
		if accessKey != "" {
			held, printErr := p.Kubectl(ctx, "-n", w.Namespace, "exec", pod, "--", "printenv", "S3_ACCESS_KEY_ID")
			if printErr != nil {
				return printErr
			}
			if strings.TrimSpace(held) != accessKey {
				return errOldKeys
			}
		}
		out, err := p.Kubectl(ctx, "-n", w.Namespace, "exec", pod, "--",
			"env", "E2E_KEY="+platform.RandomHex(8), "sh", "-ec", clientScript)
		if err != nil {
			return fmt.Errorf("%w\n%s", err, out)
		}
		return nil
	})
}

// runningPod names a running pod of a service, failing the test without one.
func runningPod(t *testing.T, namespace, serviceID string) string {
	t.Helper()
	var pod string
	platform.Eventually(t, bucketReadyTimeout, "a running pod of "+serviceID, func(ctx context.Context) (err error) {
		pod, err = servicePod(ctx, namespace, serviceID)
		return err
	})
	return pod
}

// reachesServer reports whether server answers a request from pod, and fails the test when the
// request fails for any reason but a timeout.
func reachesServer(t *testing.T, namespace, pod, server string) bool {
	t.Helper()
	out, err := p.Kubectl(t.Context(), "-n", namespace, "exec", pod, "--",
		"curl", "-sS", "-m", "5", "-o", "/dev/null", "-w", "%{http_code}", server)
	switch {
	case err == nil:
		return true
	case strings.Contains(err.Error(), "curl: (28)"):
		return false
	}
	t.Fatalf("request %s from %s/%s: %v\n%s", server, namespace, pod, err, out)
	return false
}

// servicePod names a running pod of a service that is not shutting down.
func servicePod(ctx context.Context, namespace, serviceID string) (string, error) {
	pods, err := p.Kubectl(ctx, "-n", namespace, "get", "pods",
		"-l", locolabels.LabelResourceID+"="+serviceID, "--field-selector=status.phase=Running",
		"-o", `jsonpath={range .items[*]}{.metadata.name} {.metadata.deletionTimestamp}{"\n"}{end}`)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(pods) {
		if fields := strings.Fields(line); len(fields) == 1 {
			return fields[0], nil
		}
	}
	return "", errNoServicePod
}

// s3Client reaches the bucket's endpoint through the gateway with a key pair.
func s3Client(t *testing.T, outputs map[string]string, accessKey, secretKey string) *s3.Client {
	t.Helper()
	return s3.New(s3.Options{
		HTTPClient:                 p.AppsClient(t),
		Region:                     outputs["S3_REGION"],
		BaseEndpoint:               aws.String(outputs["S3_ENDPOINT"]),
		Credentials:                credentials.NewStaticCredentialsProvider(accessKey, secretKey, ""),
		UsePathStyle:               true,
		RetryMaxAttempts:           1,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
}

// rootKeys reads the bucket server's root keys from the Secret the controller keeps them in.
func rootKeys(t *testing.T, w *platform.Workspace, bucketID string) [2]string {
	t.Helper()
	var keys [2]string
	for i, key := range []string{"RUSTFS_ACCESS_KEY", "RUSTFS_SECRET_KEY"} {
		encoded := p.MustKubectl(t, "-n", w.Namespace, "get", "secret", v1alpha1.PlacementName(bucketID)+"-root",
			"-o", "jsonpath={.data."+key+"}")
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}
		keys[i] = string(decoded)
	}
	return keys
}

func rootClient(t *testing.T, w *platform.Workspace, bucketID string, outputs map[string]string) *s3.Client {
	t.Helper()
	root := rootKeys(t, w, bucketID)
	return s3Client(t, outputs, root[0], root[1])
}

// adminStatus is the status of listing the server's users through its admin API with a key pair.
func adminStatus(t *testing.T, outputs map[string]string, accessKey, secretKey string) int {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		outputs["S3_ENDPOINT"]+"/rustfs/admin/v3/list-users", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Amz-Content-Sha256", emptyPayload)
	signing := aws.Credentials{AccessKeyID: accessKey, SecretAccessKey: secretKey}
	if err = v4.NewSigner().SignHTTP(t.Context(), signing, request, emptyPayload, "s3",
		outputs["S3_REGION"], time.Now()); err != nil {
		t.Fatal(err)
	}
	response, err := p.AppsClient(t).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	return response.StatusCode
}

func isForbidden(err error) bool {
	response, ok := errors.AsType[*awshttp.ResponseError](err)
	return ok && response.HTTPStatusCode() == http.StatusForbidden
}

// listObjects lists one folder through ListBucketObjects, waiting while the API finds the
// bucket not ready.
func listObjects(t *testing.T, resourceID, environmentID, prefix string) ([]string, []string) {
	t.Helper()
	var listed *resourcev1.ListBucketObjectsResponse
	platform.Eventually(t, bucketReadyTimeout, "ListBucketObjects of "+prefix, func(ctx context.Context) (err error) {
		listed, err = p.User.Resource.ListBucketObjects(ctx, &resourcev1.ListBucketObjectsRequest{
			ResourceId: resourceID, EnvironmentId: environmentID, Prefix: prefix,
		})
		return err
	})
	objects := make([]string, 0, len(listed.GetObjects()))
	for _, object := range listed.GetObjects() {
		objects = append(objects, object.GetKey())
	}
	return listed.GetFolders(), objects
}

// download GETs link through the gateway without credentials.
func download(t *testing.T, link string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, link, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := p.AppsClient(t).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body bytes.Buffer
	if _, err := io.Copy(&body, response.Body); err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, body.String()
}

// signedDownloadLogged returns nil once the bucket's logs hold the signed download's access log
// and fails at once when any log of the bucket holds the signature.
func signedDownloadLogged(
	ctx context.Context,
	w *platform.Workspace,
	bucketID string,
	since time.Time,
	signature string,
) error {
	logs, err := p.User.Observability.QueryLogs(ctx, &observabilityv1.QueryLogsRequest{
		Scope: &observabilityv1.Scope{WorkspaceId: w.ID, ResourceIds: []string{bucketID}},
		Params: &observabilityv1.QueryLogsParams{
			StartTime: timestamppb.New(since.Add(-time.Minute)),
			EndTime:   timestamppb.Now(),
			PageSize:  bucketLogPage,
		},
	})
	if err != nil {
		return err
	}
	logged := false
	for _, entry := range logs.GetEntries() {
		text := fmt.Sprint(entry.GetBody(), entry.GetLogAttributes(), entry.GetResourceAttributes())
		if strings.Contains(text, signature) {
			return fmt.Errorf("%w: %s", errSignatureInLog, text)
		}
		path := entry.GetLogAttributes()["path"]
		logged = logged || strings.Contains(path, "/"+linkedKey+"?") && strings.Contains(path, "X-Amz-Signature=")
	}
	if !logged {
		return errNoDownloadLog
	}
	return nil
}

// bucketTraffic returns nil once RustFS's request count and the gateway's request metrics of the
// bucket report its traffic.
func bucketTraffic(ctx context.Context, w *platform.Workspace, bucketID string, since time.Time) error {
	start, end := timestamppb.New(since.Add(-time.Minute)), timestamppb.Now()
	series, err := p.User.Observability.QueryMetrics(ctx, &observabilityv1.QueryMetricsRequest{
		Scope: &observabilityv1.Scope{WorkspaceId: w.ID, ResourceIds: []string{bucketID}},
		Params: &observabilityv1.QueryMetricsParams{
			MetricName: "rustfs_s3_http_requests_total", StartTime: start, EndTime: end,
			IntervalSeconds: metricInterval, Aggregation: maxAggregation,
		},
	})
	if err != nil {
		return err
	}
	counted := false
	for _, s := range series.GetSeries() {
		for _, point := range s.GetPoints() {
			counted = counted || point.GetValue() > 0
		}
	}
	if !counted {
		return errNoRequestCount
	}
	requests, err := p.User.Observability.QueryRequestMetrics(ctx, &observabilityv1.QueryRequestMetricsRequest{
		WorkspaceId: w.ID, EnvironmentId: w.EnvironmentID, ResourceId: bucketID,
		StartTime: start, EndTime: end, IntervalSeconds: metricInterval, CombinePaths: true,
	})
	if err != nil {
		return err
	}
	var total, in, out uint64
	timed := false
	for _, b := range requests.GetBuckets() {
		total, in, out = total+b.GetRequests(), in+b.GetBytesIn(), out+b.GetBytesOut()
		timed = timed || !math.IsNaN(b.GetTtfbP95Millis())
	}
	if total == 0 || in == 0 || out == 0 || !timed {
		return fmt.Errorf("%w: requests %d, bytes in %d, bytes out %d, time to first byte measured %t",
			errNoTraffic, total, in, out, timed)
	}
	return nil
}
