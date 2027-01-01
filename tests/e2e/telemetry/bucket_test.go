package telemetry

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/team-loco/loco/gen/go/loco/admin/v1"
	auditv1 "github.com/team-loco/loco/gen/go/loco/audit/v1"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/internal/systemtenant"
	locolabels "github.com/team-loco/loco/k8sapi/labels"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const (
	bucket = "files"
	// linkedKey is the object the API links and deletes; sharedKey is the object each bucket of
	// the isolation checks holds.
	linkedKey    = "top.txt"
	sharedKey    = "shared.txt"
	keptKey      = "kept.txt"
	suspendedKey = "suspended.txt"
	bucketClient = "e2e-bucket-client"
	// bucketReadyTimeout covers the controller's setup of the bucket in the shared object store.
	bucketReadyTimeout = 5 * time.Minute
	// usageTimeout covers two of RustFS's 300-second usage samples; the first can miss a new bucket.
	usageTimeout = 12 * time.Minute
	// tmpExpiryDays is the expiry rule for tmp/ of a bucket the tests declare in loco.yaml.
	tmpExpiryDays = 7
	// allowedOrigin is the website every test bucket lets use it from the browser; refusedOrigin is one
	// it does not.
	allowedOrigin = "https://app.e2e.example.com"
	refusedOrigin = "https://other.e2e.example.com"
	// abortUploadDays is the age at which every bucket aborts an unfinished multipart upload.
	abortUploadDays = 1
	// previousKeysLeft is how long the previous keys keep working once the test shortens their grace.
	previousKeysLeft = time.Minute
	// bucketLogPage is the most log entries the e2e API returns in one page.
	bucketLogPage = 1000
	// emptyPayload is the SHA-256 of an empty request body.
	emptyPayload = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	// The shared object store's Service, port and root keys' Secret in the worker's namespace.
	objectStore       = "loco-object-store"
	objectStorePort   = 9000
	objectStoreSecret = objectStore + "-root"
	// adminUsers is a path of RustFS's admin API.
	adminUsers  = "/rustfs/admin/v3/list-users"
	usageMetric = "rustfs_bucket_usage_usage_bytes"
)

var (
	errBucketNotReady = errors.New("the bucket is not ready")
	errBucketRemains  = errors.New("the bucket remains")
	errNoServicePod   = errors.New("no running pod of the service")
	errOldKeys        = errors.New("the client still holds the old keys")
	errNotForbidden   = errors.New("want 403")
	errKeysWork       = errors.New("the keys still work")
	errSignatureInLog = errors.New("a log entry holds the signed URL's signature")
	errNoDownloadLog  = errors.New("no access log of the signed download")
	errNoPathStyleLog = errors.New("no access log of the path-style request")
	errNoUsage        = errors.New("no usage of the bucket")
	errNoTraffic      = errors.New("the gateway reports no traffic of the bucket")
	errReadsBucket    = errors.New("another workspace reads the bucket")
	errAdminStatus    = errors.New("the object store's admin API refused")
)

// clientScript puts, gets, lists and deletes an object and reads the bucket's location with the AWS CLI,
// with its default addressing, which is path-style, and virtual-hosted, through the endpoint, region,
// bucket and keys of the service's bucket outputs.
const clientScript = `printf '%s\n' "$E2E_GATEWAY_CA" > /tmp/e2e-ca.pem
export AWS_CONFIG_FILE=/tmp/e2e-aws-config AWS_CA_BUNDLE=/tmp/e2e-ca.pem \
  AWS_ACCESS_KEY_ID="$S3_ACCESS_KEY_ID" AWS_SECRET_ACCESS_KEY="$S3_SECRET_ACCESS_KEY" \
  AWS_REGION="$S3_REGION" AWS_ENDPOINT_URL_S3="$S3_ENDPOINT"
object="s3://$S3_BUCKET/e2e/$E2E_KEY"
printf '%s' "$E2E_KEY" > /tmp/e2e-object
for style in auto virtual; do
  printf '[default]\ns3 =\n  addressing_style = %s\n' "$style" > /tmp/e2e-aws-config
  aws s3 cp --only-show-errors /tmp/e2e-object "$object"
  [ "$(aws s3 cp --only-show-errors "$object" -)" = "$E2E_KEY" ]
  aws s3 ls "s3://$S3_BUCKET/e2e/" | grep -q " $E2E_KEY\$"
  aws s3 rm --only-show-errors "$object"
  [ -z "$(aws s3 ls "s3://$S3_BUCKET/e2e/$E2E_KEY" || true)" ]
  [ "$(aws s3api get-bucket-location --bucket "$S3_BUCKET" --output text)" = "$S3_REGION" ]
done
echo ok`

// A sampled W3C request goes straight to RustFS so the parent is known even when
// the gateway samples independently. The pool is shared by every workspace.
func TestObjectStoreTracesReachOnlyTheSystemTenant(t *testing.T) {
	t.Parallel()
	port := p.PortForward(t, p.Namespace, "service/"+objectStore, objectStorePort)
	endpoint := "http://127.0.0.1:" + strconv.Itoa(port)
	traceID, parent := platform.RandomHex(16), platform.RandomHex(8)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, endpoint+"/private-bucket/private-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Traceparent", "00-"+traceID+"-"+parent+"-01")
	req.Header.Set("Tracestate", "vendor=private")
	status, _, err := fetch(p.AppsClient(t), req)
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusForbidden {
		t.Fatalf("anonymous object GET returned %d, want 403", status)
	}
	waitCount(t, "the denied object request without its path or authorization events", fmt.Sprintf(
		"SELECT toUInt8(count() = 1 AND countIf(ParentSpanId = '%s' "+
			"AND WorkspaceId = '%s' AND OrganizationId = '' AND ResourceId = '' "+
			"AND ServiceName = '%s' AND ResourceAttributes['loco.cluster.id'] = '%s' "+
			"AND SpanAttributes['method'] = 'GET' AND startsWith(SpanAttributes['status_code'], '403') "+
			"AND length(SpanAttributes) = 2 AND empty(Events.Name) AND TraceState = '') = 1) "+
			"FROM otel_traces WHERE TraceId = '%s'",
		parent, systemtenant.WorkspaceID, objectStore, p.ClusterID, traceID,
	), func(count int) bool { return count == 1 })
}

// TestABucketServesTheServiceThatReadsItsOutputs checks a bucket in the shared object store serves
// the service that reads its outputs, holds its rules, refuses its keys anything but its own
// objects, keeps another workspace's bucket apart, hides the store's admin API, retires rotated
// keys after their grace, and leaves the other bucket whole once deleted.
func TestABucketServesTheServiceThatReadsItsOutputs(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	dir := t.TempDir()
	started := time.Now()
	platform.WriteLocoFile(t, dir, bucketFile(t, "1", tmpExpiryDays, true))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	bucketID := w.ResourceID(t, bucket)
	clientID := w.ResourceID(t, bucketClient)

	other := w.NewWorkspace(t, "e2e-bucket-other")
	otherDir := t.TempDir()
	platform.WriteLocoFile(t, otherDir, locofile.File{
		Partial:  "other",
		Services: map[string]locofile.Service{"other": platform.ImageService(p.PublicImage)},
		Buckets:  map[string]locofile.Bucket{bucket: bucketSpec(tmpExpiryDays)},
	})
	other.MustLoco(t, otherDir, "deploy", "--yes", "--wait")
	otherBucketID := other.ResourceID(t, bucket)

	waitBucketReady(t, w, bucketID)
	waitBucketReady(t, other, otherBucketID)
	t.Logf("buckets ready %s after the deploy started", time.Since(started).Round(time.Second))
	outputs := bucketOutputs(t, w, dir)
	otherOutputs := bucketOutputs(t, other, otherDir)
	store := newRootStore(t)

	t.Run("the outputs name the bucket's regional endpoint", func(t *testing.T) {
		endpoint := "https://s3." + p.Region + "." + p.Domain
		if outputs["S3_ENDPOINT"] != endpoint || outputs["S3_REGION"] != p.Region {
			t.Errorf("S3_ENDPOINT %q, S3_REGION %q, want %q, %q",
				outputs["S3_ENDPOINT"], outputs["S3_REGION"], endpoint, p.Region)
		}
		if outputs["S3_BUCKET"] == otherOutputs["S3_BUCKET"] {
			t.Errorf("two workspaces' buckets named %s share the S3 name %s", bucket, outputs["S3_BUCKET"])
		}
	})

	t.Run("the service reaches the bucket through its outputs", func(t *testing.T) {
		runClient(t, w, clientID, "")
	})

	t.Run("the region's S3 address lists only the keys' own bucket", func(t *testing.T) {
		listsOwnBucketOnly(t, outputs)
	})

	t.Run("the bucket holds its expiry rule and aborts unfinished uploads", func(t *testing.T) {
		holdsRules(t, store, outputs["S3_BUCKET"])
	})

	t.Run("browsers may use the bucket from its allowed origin only", func(t *testing.T) {
		keys := s3Client(t, outputs, outputs["S3_ACCESS_KEY_ID"], outputs["S3_SECRET_ACCESS_KEY"])
		for style, client := range map[string]*s3.Client{
			"at the bucket's address":    keys,
			"at the region's S3 address": pathStyle(keys),
		} {
			t.Run(style, func(t *testing.T) {
				answersBrowsers(t, client, outputs["S3_BUCKET"])
			})
		}
	})

	t.Run("the keys reach objects only", func(t *testing.T) {
		refusesBucketCalls(t, s3Client(t, outputs, outputs["S3_ACCESS_KEY_ID"], outputs["S3_SECRET_ACCESS_KEY"]),
			outputs["S3_BUCKET"])
	})

	t.Run("signatures hold when a proxy replaces Accept-Encoding", func(t *testing.T) {
		signaturesSurviveAProxy(t, store, outputs)
	})

	t.Run("the gateway hides the object store's admin API", func(t *testing.T) {
		gatewayHidesAdminAPI(t, store, outputs)
	})

	t.Run("no workload pod reaches the object store but through the gateway", func(t *testing.T) {
		server := fmt.Sprintf("http://%s.%s.svc:%d/health", objectStore, p.Namespace, objectStorePort)
		for _, workload := range []struct{ namespace, serviceID string }{
			{w.Namespace, clientID}, {other.Namespace, other.ResourceID(t, "other")},
		} {
			if reachesServer(t, workload.namespace, runningPod(t, workload.namespace, workload.serviceID), server) {
				t.Errorf("a pod of %s reaches the object store's Service", workload.namespace)
			}
		}
	})

	t.Run("each workspace's keys are refused on the other's bucket", func(t *testing.T) {
		for _, held := range []map[string]string{outputs, otherOutputs} {
			keys := s3Client(t, held, held["S3_ACCESS_KEY_ID"], held["S3_SECRET_ACCESS_KEY"])
			put(t, keys, held["S3_BUCKET"], sharedKey, held["S3_BUCKET"])
		}
		refusedOnBucket(t, outputs, otherOutputs)
		refusedOnBucket(t, otherOutputs, outputs)
	})

	t.Run("rotated keys work at once and old keys until their grace ends", func(t *testing.T) {
		w.MustLoco(t, dir, "bucket", "rotate-keys", bucket, "--yes")
		rotated := bucketOutputs(t, w, dir)
		if rotated["S3_ACCESS_KEY_ID"] == outputs["S3_ACCESS_KEY_ID"] {
			t.Fatal("rotating kept the access key")
		}
		fresh := s3Client(t, rotated, rotated["S3_ACCESS_KEY_ID"], rotated["S3_SECRET_ACCESS_KEY"])
		platform.Eventually(t, bucketReadyTimeout, "the rotated keys to list the bucket",
			func(ctx context.Context) error { return listBucket(ctx, fresh, rotated["S3_BUCKET"]) })
		old := s3Client(t, outputs, outputs["S3_ACCESS_KEY_ID"], outputs["S3_SECRET_ACCESS_KEY"])
		if err := listBucket(t.Context(), old, outputs["S3_BUCKET"]); err != nil {
			t.Errorf("the old keys after rotating: %v", err)
		}
		// Each expiry change places the bucket again with the keys and grace the API holds.
		redeployBucket(t, w, dir, bucketID, "2", tmpExpiryDays+1)
		runClient(t, w, clientID, rotated["S3_ACCESS_KEY_ID"])
		if err := listBucket(t.Context(), old, outputs["S3_BUCKET"]); err != nil {
			t.Errorf("the old keys after the bucket was placed again within their grace: %v", err)
		}
		// The API's grace is a day and no setting shortens it, so the test ends it in the database.
		shortenKeyGrace(t, bucketID, w.EnvironmentID)
		redeployBucket(t, w, dir, bucketID, "3", tmpExpiryDays+2)
		platform.Eventually(t, bucketReadyTimeout, "the old keys to stop", func(ctx context.Context) error {
			err := listBucket(ctx, old, outputs["S3_BUCKET"])
			if isForbidden(err) {
				return nil
			}
			return fmt.Errorf("%w: %w", errKeysWork, err)
		})
		if err := listBucket(t.Context(), fresh, rotated["S3_BUCKET"]); err != nil {
			t.Errorf("the rotated keys after the old keys stopped: %v", err)
		}
	})

	t.Run("a suspended organization's bucket serves its objects and takes no writes", func(t *testing.T) {
		keepsObjectsWhileSuspended(t, w, bucketOutputs(t, w, dir), otherOutputs)
	})

	t.Run("deleting the bucket removes its data and keys and leaves the other bucket", func(t *testing.T) {
		current := bucketOutputs(t, w, dir)
		keys := s3Client(t, current, current["S3_ACCESS_KEY_ID"], current["S3_SECRET_ACCESS_KEY"])
		name := current["S3_BUCKET"]
		members, err := store.groupMembers(t.Context(), name)
		if err != nil || !slices.Contains(members, current["S3_ACCESS_KEY_ID"]) {
			t.Fatalf("the bucket's group holds %v (%v), want its access key", members, err)
		}
		otherKeys := s3Client(t, otherOutputs, otherOutputs["S3_ACCESS_KEY_ID"], otherOutputs["S3_SECRET_ACCESS_KEY"])
		put(t, otherKeys, otherOutputs["S3_BUCKET"], keptKey, keptKey)
		platform.WriteLocoFile(t, dir, bucketFile(t, "4", tmpExpiryDays, false))
		w.MustLoco(t, dir, "deploy", "--yes", "--wait", "--confirm-destructive")
		platform.Eventually(t, bucketReadyTimeout, "the bucket, its objects and its keys to be deleted",
			func(ctx context.Context) error { return bucketGone(ctx, w, store, keys, name) })
		if got := get(t, otherKeys, otherOutputs["S3_BUCKET"], keptKey); got != keptKey {
			t.Errorf("the other bucket's object reads %q after the delete", got)
		}
	})
}

// keepsObjectsWhileSuspended suspends and resumes the workspace's organization around an object, and
// waits for the organization's other bucket to follow both.
func keepsObjectsWhileSuspended(t *testing.T, w *platform.Workspace, outputs, otherOutputs map[string]string) {
	t.Helper()
	keys := s3Client(t, outputs, outputs["S3_ACCESS_KEY_ID"], outputs["S3_SECRET_ACCESS_KEY"])
	name := outputs["S3_BUCKET"]
	put(t, keys, name, suspendedKey, suspendedKey)
	otherKeys := s3Client(t, otherOutputs, otherOutputs["S3_ACCESS_KEY_ID"], otherOutputs["S3_SECRET_ACCESS_KEY"])
	clients := map[string]*s3.Client{name: keys, otherOutputs["S3_BUCKET"]: otherKeys}
	write := func(ctx context.Context, bucketName string) error {
		_, err := clients[bucketName].PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String(bucketName), Key: aws.String(suspendedKey + "-write"), Body: strings.NewReader("write"),
		})
		return err
	}
	if _, err := p.Admin.OrgAdmin.SuspendOrg(
		t.Context(), &adminv1.SuspendOrgRequest{OrgId: w.OrgID, Reason: "e2e bucket suspension"},
	); err != nil {
		t.Fatal(err)
	}
	for bucketName := range clients {
		platform.Eventually(t, bucketReadyTimeout, "the suspended bucket "+bucketName+" to refuse writes",
			func(ctx context.Context) error {
				if err := write(ctx, bucketName); !isForbidden(err) {
					return fmt.Errorf("%w: %w", errKeysWork, err)
				}
				return nil
			})
	}
	if got := get(t, keys, name, suspendedKey); got != suspendedKey {
		t.Errorf("the object reads %q while its organization is suspended", got)
	}
	if _, err := p.Admin.OrgAdmin.ResumeOrg(t.Context(), &adminv1.ResumeOrgRequest{OrgId: w.OrgID}); err != nil {
		t.Fatal(err)
	}
	for bucketName := range clients {
		platform.Eventually(t, bucketReadyTimeout, "the resumed bucket "+bucketName+" to take writes",
			func(ctx context.Context) error { return write(ctx, bucketName) })
	}
	if got := get(t, keys, name, suspendedKey); got != suspendedKey {
		t.Errorf("the object reads %q after its organization resumed", got)
	}
}

// listsOwnBucketOnly checks the region's S3 address lists the keys' bucket and no other, and nothing without keys.
func listsOwnBucketOnly(t *testing.T, outputs map[string]string) {
	t.Helper()
	keys := s3Client(t, outputs, outputs["S3_ACCESS_KEY_ID"], outputs["S3_SECRET_ACCESS_KEY"])
	listed, err := keys.ListBuckets(t.Context(), &s3.ListBucketsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Buckets) != 1 || aws.ToString(listed.Buckets[0].Name) != outputs["S3_BUCKET"] {
		t.Errorf("ListBuckets with the keys of %s returned %d buckets, want only that one",
			outputs["S3_BUCKET"], len(listed.Buckets))
	}
	if status, body := download(t, outputs["S3_ENDPOINT"]+"/"); status != http.StatusForbidden ||
		strings.Contains(body, "<Bucket") {
		t.Errorf("the S3 address without keys: HTTP %d %s, want 403 naming no bucket", status, body)
	}
}

// holdsRules checks the bucket expires tmp/ after tmpExpiryDays and aborts unfinished uploads after
// abortUploadDays, and holds no other rule.
func holdsRules(t *testing.T, store rootStore, name string) {
	t.Helper()
	lifecycle, err := store.s3().GetBucketLifecycleConfiguration(t.Context(),
		&s3.GetBucketLifecycleConfigurationInput{Bucket: aws.String(name)})
	if err != nil {
		t.Fatal(err)
	}
	expires, aborts := false, false
	for _, rule := range lifecycle.Rules {
		prefix := ""
		if rule.Filter != nil {
			prefix = aws.ToString(rule.Filter.Prefix)
		}
		if rule.Expiration != nil && aws.ToInt32(rule.Expiration.Days) == tmpExpiryDays && prefix == "tmp/" {
			expires = true
		}
		if rule.AbortIncompleteMultipartUpload != nil &&
			aws.ToInt32(rule.AbortIncompleteMultipartUpload.DaysAfterInitiation) == abortUploadDays {
			aborts = true
		}
	}
	if !expires || !aborts || len(lifecycle.Rules) != 2 {
		t.Errorf("lifecycle rules: expires %t, aborts %t, %d rules; want tmp/ after %d days and "+
			"unfinished uploads aborted after %d, and nothing else",
			expires, aborts, len(lifecycle.Rules), tmpExpiryDays, abortUploadDays)
	}
}

// answersBrowsers checks an unsigned preflight and a signed upload from an allowed and a refused origin.
func answersBrowsers(t *testing.T, client *s3.Client, name string) {
	t.Helper()
	upload, err := s3.NewPresignClient(client).PresignPutObject(t.Context(), &s3.PutObjectInput{
		Bucket: aws.String(name), Key: aws.String("e2e/browser.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, origin string) (int, http.Header) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, upload.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Origin", origin)
		if method == http.MethodOptions {
			request.Header.Set("Access-Control-Request-Method", http.MethodPut)
			request.Header.Set("Access-Control-Request-Headers", "content-type")
		}
		response, err := p.AppsClient(t).Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		return response.StatusCode, response.Header
	}
	for _, method := range []string{http.MethodOptions, http.MethodPut} {
		status, headers := send(method, allowedOrigin)
		origins := headers.Values("Access-Control-Allow-Origin")
		if status != http.StatusOK || !slices.Equal(origins, []string{allowedOrigin}) {
			t.Errorf("%s from the allowed origin: HTTP %d, Access-Control-Allow-Origin %q, want 200 and one %s",
				method, status, origins, allowedOrigin)
		}
		if exposed := headers.Get("Access-Control-Expose-Headers"); method == http.MethodPut && exposed != "ETag" {
			t.Errorf("the upload exposes %q, want ETag", exposed)
		}
		status, headers = send(method, refusedOrigin)
		if method == http.MethodOptions && status != http.StatusForbidden {
			t.Errorf("preflight from another origin: HTTP %d, want 403", status)
		}
		if granted := headers.Values("Access-Control-Allow-Origin"); len(granted) > 0 {
			t.Errorf("%s from another origin: Access-Control-Allow-Origin %q, want none", method, granted)
		}
	}
}

// signaturesSurviveAProxy writes and reads as clients whose Accept-Encoding a proxy replaced after they
// signed it, and as one that signs gzip.
func signaturesSurviveAProxy(t *testing.T, store rootStore, outputs map[string]string) {
	t.Helper()
	if outputs["S3_FORCE_PATH_STYLE"] != "false" {
		t.Errorf("S3_FORCE_PATH_STYLE = %q on a worker without a hostname", outputs["S3_FORCE_PATH_STYLE"])
	}
	for _, encoding := range []string{"br, gzip", "gzip, br", "gzip,br;q=0.9"} {
		keys := s3Client(t, outputs, outputs["S3_ACCESS_KEY_ID"], outputs["S3_SECRET_ACCESS_KEY"])
		proxied := s3.New(keys.Options(), func(o *s3.Options) {
			o.HTTPClient = proxiedClient(p.AppsClient(t), encoding)
		})
		for style, client := range map[string]*s3.Client{"host": proxied, "path": pathStyle(proxied)} {
			object := "proxied-" + style + ".txt"
			put(t, client, outputs["S3_BUCKET"], object, encoding)
			if got := get(t, client, outputs["S3_BUCKET"], object); got != encoding {
				t.Errorf("%s-style object through Accept-Encoding %q reads %q", style, encoding, got)
			}
		}
	}
	request, err := http.NewRequestWithContext(
		t.Context(), http.MethodGet, outputs["S3_ENDPOINT"]+"/"+outputs["S3_BUCKET"]+"/e2e-missing.txt", nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept-Encoding", "gzip")
	if err = store.sign(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	status, body, err := fetch(store.client, request)
	if err != nil || status != http.StatusNotFound || !strings.Contains(body, "<Code>NoSuchKey</Code>") {
		t.Errorf("a client that signs gzip: HTTP %d %s (%v), want the store's 404", status, body, err)
	}
}

// gatewayHidesAdminAPI asks for RustFS's own paths with the root keys, whatever Accept-Encoding a request names.
func gatewayHidesAdminAPI(t *testing.T, store rootStore, outputs map[string]string) {
	t.Helper()
	if status, body := store.get(t, store.endpoint+adminUsers); status != http.StatusOK {
		t.Fatalf(
			"%s at the object store's Service with the root keys: HTTP %d %s, want 200",
			adminUsers,
			status,
			body,
		)
	}
	host := "https://" + outputs["S3_BUCKET"] + ".s3." + p.Region + "." + p.Domain
	if status, body := store.get(t, host+"/e2e-missing.txt"); status != http.StatusNotFound ||
		!strings.Contains(body, "<Code>NoSuchKey</Code>") {
		t.Errorf("a missing object through the gateway: HTTP %d %s, want the store's 404 NoSuchKey", status, body)
	}
	for _, path := range []string{
		adminUsers, "/minio/admin/v3/list-users", "/rustfs/rpc/read_file", "/node_service.NodeService/Ping",
		"/rustfs/console/", "/profile", "/iceberg/v1/config", "/_iceberg/v1/config",
	} {
		for _, target := range []string{host + path, outputs["S3_ENDPOINT"] + path} {
			for _, encoding := range []string{"identity", "br", "gzip, br"} {
				proxied := store
				proxied.client = proxiedClient(store.client, encoding)
				status, body := proxied.get(t, target)
				if status != http.StatusNotFound || strings.Contains(body, "<Error>") {
					t.Errorf("%s with the root keys and Accept-Encoding %q: HTTP %d %s, want the gateway's 404",
						target, encoding, status, body)
				}
			}
		}
	}
	keys := s3Client(t, outputs, outputs["S3_ACCESS_KEY_ID"], outputs["S3_SECRET_ACCESS_KEY"])
	object := "rustfs/e2e.txt"
	put(t, keys, outputs["S3_BUCKET"], object, object)
	if got := get(t, keys, outputs["S3_BUCKET"], object); got != object {
		t.Errorf("object %s reads %q", object, got)
	}
}

// refusesBucketCalls checks keys get 403 on every call to the bucket but its objects.
func refusesBucketCalls(t *testing.T, keys *s3.Client, bucketName string) {
	t.Helper()
	name := aws.String(bucketName)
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
		"PutBucketCors": func() error {
			_, err := keys.PutBucketCors(t.Context(), &s3.PutBucketCorsInput{
				Bucket: name,
				CORSConfiguration: &s3types.CORSConfiguration{CORSRules: []s3types.CORSRule{{
					AllowedOrigins: []string{"*"}, AllowedMethods: []string{http.MethodGet},
				}}},
			})
			return err
		}(),
		"DeleteBucketCors": func() error {
			_, err := keys.DeleteBucketCors(t.Context(), &s3.DeleteBucketCorsInput{Bucket: name})
			return err
		}(),
		"PutBucketTagging": func() error {
			_, err := keys.PutBucketTagging(t.Context(), &s3.PutBucketTaggingInput{
				Bucket:  name,
				Tagging: &s3types.Tagging{TagSet: []s3types.Tag{{Key: aws.String("e2e"), Value: aws.String("e2e")}}},
			})
			return err
		}(),
	} {
		if !isForbidden(err) {
			t.Errorf("%s with the application keys: %v, %v", call, err, errNotForbidden)
		}
	}
}

// bucketGone returns nil once the bucket's resource, its bucket in the object store, its group and
// its keys are gone.
func bucketGone(ctx context.Context, w *platform.Workspace, store rootStore, keys *s3.Client, name string) error {
	if _, err := w.Resource(ctx, bucket); !platform.IsNotFound(err) {
		return fmt.Errorf("%w: get resource: %w", errBucketRemains, err)
	}
	_, err := store.s3().HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(name)})
	if !isNotFound(err) {
		return fmt.Errorf("%w in the object store: %w", errBucketRemains, err)
	}
	members, err := store.groupMembers(ctx, name)
	if err != nil {
		return err
	}
	if members != nil {
		return fmt.Errorf("%w: its group holds %v", errBucketRemains, members)
	}
	if err := listBucket(ctx, keys, name); !isForbidden(err) {
		return fmt.Errorf("%w: listing it with its keys: %w", errBucketRemains, err)
	}
	return nil
}

// TestTheAPIBrowsesABucketAndKeepsSignedURLsOutOfTelemetry checks the object RPCs list, link and
// delete a bucket's objects, that a link downloads from the bucket's own host without credentials
// and its signature reaches no log, and that the bucket's logs, request metrics and usage reach its
// workspace and no other.
func TestTheAPIBrowsesABucketAndKeepsSignedURLsOutOfTelemetry(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	dir := t.TempDir()
	started := time.Now()
	w.MustLoco(t, dir, "bucket", "create", bucket, "--region", p.Region)
	bucketID := w.ResourceID(t, bucket)
	waitBucketReady(t, w, bucketID)
	t.Logf("bucket ready %s after its create started", time.Since(started).Round(time.Second))
	outputs := bucketOutputs(t, w, dir)
	keys := s3Client(t, outputs, outputs["S3_ACCESS_KEY_ID"], outputs["S3_SECRET_ACCESS_KEY"])
	marker := platform.RandomHex(8)
	for _, key := range []string{linkedKey, "docs/a.txt", "docs/2026/b.txt"} {
		put(t, keys, outputs["S3_BUCKET"], key, marker)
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

	t.Run("loco bucket uploads, lists, downloads and deletes an object", func(t *testing.T) {
		key := "cli/a+b é%20.txt"
		if err := os.WriteFile(filepath.Join(dir, "upload.txt"), []byte(marker), 0o600); err != nil {
			t.Fatal(err)
		}
		uploaded := w.Loco(t.Context(), dir, p.AppsEnv(), "bucket", "upload", bucket, "upload.txt", key)
		if uploaded.Err != nil {
			t.Fatalf("loco bucket upload: %v:\n%s", uploaded.Err, uploaded.Output())
		}
		if listed := w.MustLoco(t, dir, "bucket", "list", bucket, "cli"); !strings.Contains(listed.Stdout, key) {
			t.Errorf("loco bucket list printed no %s:\n%s", key, listed.Output())
		}
		downloaded := w.Loco(t.Context(), dir, p.AppsEnv(), "bucket", "download", bucket, key, "-")
		if downloaded.Err != nil || downloaded.Stdout != marker {
			t.Errorf("loco bucket download: %v, want %s:\n%s", downloaded.Err, marker, downloaded.Output())
		}
		w.MustLoco(t, dir, "bucket", "delete", bucket, key, "--yes")
		if _, objects := listObjects(t, bucketID, w.EnvironmentID, "cli/"); len(objects) != 0 {
			t.Errorf("objects after loco bucket delete: %v", objects)
		}
	})

	var signature string
	t.Run("GetBucketObjectURL links a download for 7 days that needs no credentials", func(t *testing.T) {
		link, err := p.User.Resource.GetBucketObjectURL(t.Context(), &resourcev1.GetBucketObjectURLRequest{
			ResourceId: bucketID, EnvironmentId: w.EnvironmentID, Key: linkedKey,
			Lifetime: durationpb.New(7 * 24 * time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := url.Parse(link.GetUrl())
		if err != nil {
			t.Fatal(err)
		}
		if host := outputs["S3_BUCKET"] + ".s3." + p.Region + "." + p.Domain; parsed.Host != host ||
			parsed.Path != "/"+linkedKey {
			t.Errorf("link %s, want https://%s/%s", parsed.Redacted(), host, linkedKey)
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
		assertLinkAudited(t, w, bucketID)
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
			t.Fatal("the link's subtest left no signature to look for")
		}
		platform.Eventually(t, telemetryTimeout, "the redacted access log of the signed download",
			func(ctx context.Context) error {
				return signedDownloadLogged(ctx, w, w.EnvironmentID, bucketID, started)
			})
		// An empty environment reads every environment of the workspace.
		if err := signedDownloadLogged(t.Context(), w, "", bucketID, started); err != nil {
			t.Errorf("the workspace's logs of every environment: %v", err)
		}
		noLogHolds(t, w, bucketID, started, signature)
	})

	t.Run("a path-style request reaches the bucket's logs", func(t *testing.T) {
		const object = "docs/a.txt"
		if got := get(t, pathStyle(keys), outputs["S3_BUCKET"], object); got != marker {
			t.Fatalf("object %s reads %q, want %q", object, got, marker)
		}
		platform.Eventually(t, telemetryTimeout, "the access log of the path-style request",
			func(ctx context.Context) error {
				logs, err := bucketLogs(ctx, w, w.EnvironmentID, bucketID, started)
				if err != nil {
					return err
				}
				for _, entry := range logs.GetEntries() {
					if strings.HasPrefix(entry.GetLogAttributes()["path"], "/"+outputs["S3_BUCKET"]+"/"+object) {
						return nil
					}
				}
				return errNoPathStyleLog
			})
	})

	t.Run("the bucket's requests reach its metrics", func(t *testing.T) {
		platform.Eventually(t, telemetryTimeout, "the bucket's request metrics", func(ctx context.Context) error {
			return bucketTraffic(ctx, w, bucketID, started)
		})
	})

	t.Run("the bucket's usage reaches its metrics", func(t *testing.T) {
		platform.Eventually(t, usageTimeout, "the bucket's usage", func(ctx context.Context) error {
			return bucketUsage(ctx, w, bucketID, started)
		})
	})

	t.Run("another workspace naming the bucket reads nothing of it", func(t *testing.T) {
		stranger := w.NewWorkspace(t, "e2e-bucket-stranger")
		if err := strangerReadsNothing(t.Context(), stranger, bucketID, started); err != nil {
			t.Error(err)
		}
	})
}

// assertLinkAudited fails the test unless the audit log records a link to linkedKey.
func assertLinkAudited(t *testing.T, w *platform.Workspace, bucketID string) {
	t.Helper()
	listed, err := p.User.Audit.ListAudit(t.Context(), &auditv1.ListAuditRequest{
		OrgId: w.OrgID, ResourceId: bucketID, Actions: []string{"bucket_object.link_created"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(listed.GetRecords(), func(record *auditv1.AuditRecord) bool {
		return record.GetData().GetFields()["key"].GetStringValue() == linkedKey
	}) {
		t.Errorf("the audit log lacks the link to %s: %v", linkedKey, listed.GetRecords())
	}
}

// noLogHolds fails the test for each of the bucket's log entries since started that holds signature.
func noLogHolds(t *testing.T, w *platform.Workspace, bucketID string, started time.Time, signature string) {
	t.Helper()
	logs, err := bucketLogs(t.Context(), w, w.EnvironmentID, bucketID, started)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range logs.GetEntries() {
		text := fmt.Sprint(entry.GetBody(), entry.GetLogAttributes(), entry.GetResourceAttributes())
		if strings.Contains(text, signature) {
			t.Errorf("%v: %s", errSignatureInLog, text)
		}
	}
}

// bucketSpec is a bucket in the run's region that expires tmp/ after days and lets allowedOrigin use it.
func bucketSpec(days int32) locofile.Bucket {
	return locofile.Bucket{
		Region: p.Region,
		Expire: []locofile.BucketExpiryRule{{Folder: "tmp/", Days: days}},
		CORS:   []locofile.BucketCORSRule{{Origins: []string{allowedOrigin}}},
	}
}

// bucketFile is the bucket that expires tmp/ after days, when withBucket, and a client service with the AWS CLI that
// reads its outputs; round changes the service so each round deploys it again.
func bucketFile(t *testing.T, round string, days int32, withBucket bool) locofile.File {
	t.Helper()
	service := locofile.Service{
		Image:   p.AWSCLIImage,
		Command: []string{"sh", "-c", `trap "exit 0" TERM; while :; do sleep 1; done`},
		Regions: map[string]locofile.Region{p.Region: platform.OneReplica()},
		Env:     map[string]string{"E2E_ROUND": round},
	}
	file := locofile.File{Partial: bucketClient, Services: map[string]locofile.Service{bucketClient: service}}
	if !withBucket {
		return file
	}
	for _, key := range bucketOutputKeys {
		service.Env[key] = "${{ " + bucket + "." + key + " }}"
	}
	service.Env["E2E_GATEWAY_CA"] = p.GatewayCA(t)
	file.Buckets = map[string]locofile.Bucket{bucket: bucketSpec(days)}
	return file
}

var bucketOutputKeys = []string{
	"S3_ENDPOINT", "S3_REGION", "S3_BUCKET", "S3_FORCE_PATH_STYLE", "S3_ACCESS_KEY_ID", "S3_SECRET_ACCESS_KEY",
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
	for _, key := range bucketOutputKeys {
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

// refusedOnBucket checks own's keys get 403 on theirs's bucket for get, put, list, a copy out of it
// and a link they sign for it.
func refusedOnBucket(t *testing.T, own, theirs map[string]string) {
	t.Helper()
	keys := s3Client(t, own, own["S3_ACCESS_KEY_ID"], own["S3_SECRET_ACCESS_KEY"])
	target := aws.String(theirs["S3_BUCKET"])
	ctx := t.Context()
	for call, err := range map[string]error{
		"GetObject": func() error {
			_, err := keys.GetObject(ctx, &s3.GetObjectInput{Bucket: target, Key: aws.String(sharedKey)})
			return err
		}(),
		"PutObject": func() error {
			_, err := keys.PutObject(ctx, &s3.PutObjectInput{
				Bucket: target, Key: aws.String("intruder.txt"), Body: strings.NewReader("intruder"),
			})
			return err
		}(),
		"ListObjectsV2": listBucket(ctx, keys, theirs["S3_BUCKET"]),
		"CopyObject": func() error {
			_, err := keys.CopyObject(ctx, &s3.CopyObjectInput{
				Bucket: aws.String(own["S3_BUCKET"]), Key: aws.String("copied.txt"),
				CopySource: aws.String(theirs["S3_BUCKET"] + "/" + sharedKey),
			})
			return err
		}(),
	} {
		if !isForbidden(err) {
			t.Errorf("%s on %s with the keys of %s: %v, %v", call, theirs["S3_BUCKET"], own["S3_BUCKET"], err,
				errNotForbidden)
		}
	}
	link, err := s3.NewPresignClient(keys).PresignGetObject(ctx,
		&s3.GetObjectInput{Bucket: target, Key: aws.String(sharedKey)})
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := download(t, link.URL); status != http.StatusForbidden {
		t.Errorf("a link to %s signed with the keys of %s: HTTP %d, want 403", theirs["S3_BUCKET"], own["S3_BUCKET"],
			status)
	}
}

// redeployBucket deploys the bucket that expires tmp/ after days and waits for its cluster to apply the
// placement.
func redeployBucket(t *testing.T, w *platform.Workspace, dir, bucketID, round string, days int32) {
	t.Helper()
	before := deployedRevision(t, t.Context(), bucketID, w.EnvironmentID)
	platform.WriteLocoFile(t, dir, bucketFile(t, round, days, true))
	w.MustLoco(t, dir, "deploy", "--yes", "--wait")
	platform.Eventually(
		t,
		bucketReadyTimeout,
		"the bucket's new placement to be applied",
		func(ctx context.Context) error {
			placement, err := p.Placement(ctx, bucketID, w.EnvironmentID)
			if err != nil {
				return err
			}
			rollout := placement.Status.Rollout
			if rollout == nil || rollout.DeployedRevision <= before ||
				rollout.DeployedRevision != placement.Status.ObservedPlacementRevision {
				return fmt.Errorf("%w: deployed revision %v, observed %d, was %d", errBucketNotReady, rollout,
					placement.Status.ObservedPlacementRevision, before)
			}
			return nil
		},
	)
}

func deployedRevision(t *testing.T, ctx context.Context, bucketID, environmentID string) int64 {
	t.Helper()
	placement, err := p.Placement(ctx, bucketID, environmentID)
	if err != nil {
		t.Fatal(err)
	}
	if placement.Status.Rollout == nil {
		t.Fatalf("the bucket's placement %s has no rollout", placement.Name)
	}
	return placement.Status.Rollout.DeployedRevision
}

// shortenKeyGrace makes the bucket's previous keys expire previousKeysLeft from now.
func shortenKeyGrace(t *testing.T, bucketID, environmentID string) {
	t.Helper()
	tag, err := p.DB.Exec(t.Context(), `UPDATE buckets SET previous_expires_at = now() + make_interval(secs => $3)
WHERE resource_id = $1 AND environment_id = $2 AND previous_expires_at IS NOT NULL`,
		bucketID, environmentID, previousKeysLeft.Seconds())
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("shortened the grace of %d buckets, want 1", tag.RowsAffected())
	}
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

// s3Client reaches buckets through the gateway at their own hosts under the outputs' endpoint, with
// the SDK's defaults and a key pair.
func s3Client(t *testing.T, outputs map[string]string, accessKey, secretKey string) *s3.Client {
	t.Helper()
	return s3.New(s3.Options{
		HTTPClient:       p.AppsClient(t),
		Region:           outputs["S3_REGION"],
		BaseEndpoint:     aws.String(outputs["S3_ENDPOINT"]),
		Credentials:      credentials.NewStaticCredentialsProvider(accessKey, secretKey, ""),
		RetryMaxAttempts: 1,
	})
}

// proxiedClient is client behind a proxy that replaces Accept-Encoding and adds a forwarded host.
func proxiedClient(client *http.Client, encoding string) *http.Client {
	proxied := *client
	proxied.Transport = roundTripper(func(request *http.Request) (*http.Response, error) {
		request = request.Clone(request.Context())
		request.Header.Set("Accept-Encoding", encoding)
		request.Header.Set("X-Forwarded-Host", "proxy.e2e.test")
		return client.Transport.RoundTrip(request)
	})
	return &proxied
}

type roundTripper func(*http.Request) (*http.Response, error)

func (r roundTripper) RoundTrip(request *http.Request) (*http.Response, error) { return r(request) }

// pathStyle is client with its requests sent to the region's S3 address, the bucket in the path.
func pathStyle(client *s3.Client) *s3.Client {
	return s3.New(client.Options(), func(o *s3.Options) { o.UsePathStyle = true })
}

func put(t *testing.T, client *s3.Client, name, key, body string) {
	t.Helper()
	if _, err := client.PutObject(t.Context(), &s3.PutObjectInput{
		Bucket: aws.String(name), Key: aws.String(key), Body: strings.NewReader(body),
	}); err != nil {
		t.Fatalf("put %s/%s: %v", name, key, err)
	}
}

func get(t *testing.T, client *s3.Client, name, key string) string {
	t.Helper()
	object, err := client.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(name), Key: aws.String(key)})
	if err != nil {
		t.Fatalf("get %s/%s: %v", name, key, err)
	}
	defer object.Body.Close()
	body, err := io.ReadAll(object.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func listBucket(ctx context.Context, client *s3.Client, name string) error {
	_, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(name)})
	return err
}

// rootStore reaches the shared object store's Service with its root keys, as the controller does.
type rootStore struct {
	client    *http.Client
	endpoint  string
	accessKey string
	secretKey string
}

func newRootStore(t *testing.T) rootStore {
	t.Helper()
	port := p.PortForward(t, p.Namespace, "service/"+objectStore, objectStorePort)
	keys := map[string]string{}
	for _, key := range []string{"accessKey", "secretKey"} {
		encoded := p.MustKubectl(t, "-n", p.Namespace, "get", "secret", objectStoreSecret,
			"-o", "jsonpath={.data."+key+"}")
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}
		keys[key] = string(decoded)
	}
	return rootStore{
		client:    p.AppsClient(t),
		endpoint:  "http://127.0.0.1:" + strconv.Itoa(port),
		accessKey: keys["accessKey"],
		secretKey: keys["secretKey"],
	}
}

// s3 is an S3 client of the object store with its root keys, path-style at its Service.
func (r rootStore) s3() *s3.Client {
	return s3.New(s3.Options{
		Region:           p.Region,
		BaseEndpoint:     aws.String(r.endpoint),
		Credentials:      credentials.NewStaticCredentialsProvider(r.accessKey, r.secretKey, ""),
		UsePathStyle:     true,
		RetryMaxAttempts: 1,
	})
}

// groupMembers returns the users of the bucket's group in the object store, nil when it has none.
func (r rootStore) groupMembers(ctx context.Context, name string) ([]string, error) {
	target := r.endpoint + "/rustfs/admin/v3/group?" + url.Values{"group": {"bucket-" + name}}.Encode()
	request, err := r.signed(ctx, target)
	if err != nil {
		return nil, err
	}
	status, body, err := fetch(r.client, request)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusNotFound:
		return nil, nil
	case http.StatusOK:
	default:
		return nil, fmt.Errorf("%w: group bucket-%s: HTTP %d %s", errAdminStatus, name, status, body)
	}
	var group struct {
		Members []string `json:"members"`
	}
	if err := json.Unmarshal([]byte(body), &group); err != nil {
		return nil, err
	}
	return group.Members, nil
}

// signed is a GET of target signed with the root keys.
func (r rootStore) signed(ctx context.Context, target string) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	return request, r.sign(ctx, request)
}

// sign signs a request without a body with the root keys.
func (r rootStore) sign(ctx context.Context, request *http.Request) error {
	request.Header.Set("X-Amz-Content-Sha256", emptyPayload)
	signing := aws.Credentials{AccessKeyID: r.accessKey, SecretAccessKey: r.secretKey}
	return v4.NewSigner().SignHTTP(ctx, signing, request, emptyPayload, "s3", p.Region, time.Now())
}

// get GETs target, at the object store's Service or through the gateway, signed with the root keys.
func (r rootStore) get(t *testing.T, target string) (int, string) {
	t.Helper()
	request, err := r.signed(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	status, body, err := fetch(r.client, request)
	if err != nil {
		t.Fatal(err)
	}
	return status, body
}

func isForbidden(err error) bool { return responseStatus(err) == http.StatusForbidden }
func isNotFound(err error) bool  { return responseStatus(err) == http.StatusNotFound }

func responseStatus(err error) int {
	if response, ok := errors.AsType[*awshttp.ResponseError](err); ok {
		return response.HTTPStatusCode()
	}
	return 0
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
	status, body, err := fetch(p.AppsClient(t), request)
	if err != nil {
		t.Fatal(err)
	}
	return status, body
}

// fetch sends request and reads the whole response body.
func fetch(client *http.Client, request *http.Request) (int, string, error) {
	response, err := client.Do(request)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, "", err
	}
	return response.StatusCode, string(body), nil
}

// bucketLogs reads the bucket's logs in the workspace's environment, or every environment when
// environmentID is empty.
func bucketLogs(ctx context.Context, w *platform.Workspace, environmentID, bucketID string, since time.Time) (
	*observabilityv1.QueryLogsResponse, error,
) {
	return p.User.Observability.QueryLogs(ctx, &observabilityv1.QueryLogsRequest{
		Scope: &observabilityv1.Scope{WorkspaceId: w.ID, EnvironmentId: environmentID, ResourceIds: []string{bucketID}},
		Params: &observabilityv1.QueryLogsParams{
			StartTime: timestamppb.New(since.Add(-time.Minute)),
			EndTime:   timestamppb.Now(),
			PageSize:  bucketLogPage,
		},
	})
}

// signedDownloadLogged returns nil once the bucket's logs hold the signed download's access log
// with its signature redacted.
func signedDownloadLogged(
	ctx context.Context,
	w *platform.Workspace,
	environmentID, bucketID string,
	since time.Time,
) error {
	logs, err := bucketLogs(ctx, w, environmentID, bucketID, since)
	if err != nil {
		return err
	}
	for _, entry := range logs.GetEntries() {
		path := entry.GetLogAttributes()["path"]
		if strings.Contains(path, "/"+linkedKey+"?") && strings.Contains(path, "X-Amz-Signature=REDACTED") {
			return nil
		}
	}
	return errNoDownloadLog
}

func requestMetrics(ctx context.Context, w *platform.Workspace, bucketID string, since time.Time) (
	*observabilityv1.QueryRequestMetricsResponse, error,
) {
	return p.User.Observability.QueryRequestMetrics(ctx, &observabilityv1.QueryRequestMetricsRequest{
		WorkspaceId: w.ID, EnvironmentId: w.EnvironmentID, ResourceIds: []string{bucketID},
		StartTime: timestamppb.New(since.Add(-time.Minute)), EndTime: timestamppb.Now(),
		IntervalSeconds: metricInterval, CombinePaths: true,
	})
}

// bucketTraffic returns nil once the gateway's request metrics of the bucket report its traffic.
func bucketTraffic(ctx context.Context, w *platform.Workspace, bucketID string, since time.Time) error {
	requests, err := requestMetrics(ctx, w, bucketID, since)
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

func bucketUsageSeries(ctx context.Context, w *platform.Workspace, bucketID string, since time.Time) (
	*observabilityv1.QueryMetricsResponse, error,
) {
	return p.User.Observability.QueryMetrics(ctx, &observabilityv1.QueryMetricsRequest{
		Scope: &observabilityv1.Scope{
			WorkspaceId: w.ID, EnvironmentId: w.EnvironmentID, ResourceIds: []string{bucketID},
		},
		Params: &observabilityv1.QueryMetricsParams{
			MetricName: usageMetric, StartTime: timestamppb.New(since.Add(-time.Minute)), EndTime: timestamppb.Now(),
			IntervalSeconds: metricInterval, Aggregation: maxAggregation,
		},
	})
}

// bucketUsage returns nil once the bucket's usage gauge reports bytes under its resource.
func bucketUsage(ctx context.Context, w *platform.Workspace, bucketID string, since time.Time) error {
	usage, err := bucketUsageSeries(ctx, w, bucketID, since)
	if err != nil {
		return err
	}
	for _, s := range usage.GetSeries() {
		for _, point := range s.GetPoints() {
			if s.GetResourceId() == bucketID && point.GetValue() > 0 {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: %d series", errNoUsage, len(usage.GetSeries()))
}

// strangerReadsNothing returns an error when the bucket's logs, request metrics or usage reach a
// workspace that does not hold it.
func strangerReadsNothing(ctx context.Context, stranger *platform.Workspace, bucketID string, since time.Time) error {
	for _, environmentID := range []string{stranger.EnvironmentID, ""} {
		logs, err := bucketLogs(ctx, stranger, environmentID, bucketID, since)
		if err = readNothing(err, len(logs.GetEntries()) > 0); err != nil {
			return fmt.Errorf("logs of environment %q: %w", environmentID, err)
		}
	}
	requests, err := requestMetrics(ctx, stranger, bucketID, since)
	counted := slices.ContainsFunc(requests.GetBuckets(),
		func(b *observabilityv1.RequestMetricBucket) bool { return b.GetRequests() > 0 })
	if err = readNothing(err, counted); err != nil {
		return fmt.Errorf("request metrics: %w", err)
	}
	usage, err := bucketUsageSeries(ctx, stranger, bucketID, since)
	if err = readNothing(err, len(usage.GetSeries()) > 0); err != nil {
		return fmt.Errorf("usage: %w", err)
	}
	return nil
}

// readNothing accepts a read that returned no rows, or that the API refused for the caller's input.
func readNothing(err error, read bool) error {
	switch connect.CodeOf(err) {
	case connect.CodeInvalidArgument, connect.CodeNotFound, connect.CodePermissionDenied:
		return nil
	}
	if err != nil {
		return err
	}
	if read {
		return errReadsBucket
	}
	return nil
}
