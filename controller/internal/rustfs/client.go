// Package rustfs speaks the parts of the S3 and RustFS admin APIs that keep one bucket, its users
// and its policy in a shared RustFS pool.
package rustfs

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // S3 requires Content-MD5 on lifecycle writes.
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	adminPrefix      = "/rustfs/admin/v3"
	signingService   = "s3"
	headerSHA256     = "X-Amz-Content-Sha256"
	headerMD5        = "Content-MD5"
	headerType       = "Content-Type"
	headerForce      = "X-Rustfs-Force-Delete"
	typeJSON         = "application/json"
	typeXML          = "application/xml"
	enabled          = "enabled"
	unknownCode      = "unknown"
	policyVersion    = "2012-10-17"
	statementAllow   = "Allow"
	ruleEnabled      = "Enabled"
	ruleIDFormat     = "expire-%d"
	abortRuleID      = "abort-incomplete-uploads"
	groupField       = "group"
	bucketARNFormat  = "arn:aws:s3:::%s"
	codeNoSuchBucket = "NoSuchBucket"
	codeOwnedByYou   = "BucketAlreadyOwnedByYou"
	codeNoSuchTagSet = "NoSuchTagSet"
	// ownerTag names the bucket tag that holds the resource ID of the Placement the bucket belongs to.
	ownerTag = "loco-resource-id"
	// abortUploadDays is how many days an unfinished multipart upload lives; its parts count toward no
	// bucket's size.
	abortUploadDays = 1
)

// errUsageShape is a usage answer that is not the JSON object RustFS 1.0.7 sends.
var errUsageShape = errors.New("unexpected usage document")

// errorCode is the shape of an S3 error code; anything else in a response is never repeated.
var errorCode = regexp.MustCompile(`^[A-Za-z]{1,64}$`)

// Client signs every request with one key pair, the pool's root credentials.
type Client struct {
	endpoint string
	region   string
	creds    aws.Credentials
	signer   *v4.Signer
	http     *http.Client
}

// New returns a client for the pool at endpoint, such as http://loco-object-store.loco.svc:9000.
func New(endpoint, region, accessKey, secretKey string, httpClient *http.Client) *Client {
	return &Client{
		endpoint: strings.TrimSuffix(endpoint, "/"),
		region:   region,
		creds:    aws.Credentials{AccessKeyID: accessKey, SecretAccessKey: secretKey},
		signer:   v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true }),
		http:     httpClient,
	}
}

// Error is a response the pool refused, with the S3 error code when it sent one. It carries no
// path or body, so it never repeats a key into a status.
type Error struct {
	Status int
	Code   string
}

func (e *Error) Error() string {
	return strings.TrimSpace(fmt.Sprintf("rustfs answered %d %s", e.Status, e.Code))
}

// notFound reports whether err is the pool saying the thing is already gone.
func notFound(err error) bool {
	refused, ok := errors.AsType[*Error](err)
	return ok && refused.Status == http.StatusNotFound
}

// CreateBucket creates the bucket and reports whether this call created it; a bucket that
// already exists is left as it is.
func (c *Client) CreateBucket(ctx context.Context, bucket string) (bool, error) {
	_, err := c.do(ctx, http.MethodPut, "/"+bucket, nil, "", nil)
	if refused, ok := errors.AsType[*Error](err); ok && refused.Code == codeOwnedByYou {
		return false, nil
	}
	return err == nil, err
}

// BucketOwner returns the owner tag of the bucket, empty when it has none.
func (c *Client) BucketOwner(ctx context.Context, bucket string) (string, error) {
	body, err := c.do(ctx, http.MethodGet, "/"+bucket+"?tagging", nil, "", nil)
	if refused, ok := errors.AsType[*Error](err); ok && refused.Code == codeNoSuchTagSet {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var tagging tagging
	if err := xml.Unmarshal(body, &tagging); err != nil {
		return "", fmt.Errorf("decode tags: %w", err)
	}
	for _, tag := range tagging.Tags {
		if tag.Key == ownerTag {
			return tag.Value, nil
		}
	}
	return "", nil
}

// SetBucketOwner replaces the bucket's tags with its owner; application keys cannot change them.
func (c *Client) SetBucketOwner(ctx context.Context, bucket, owner string) error {
	body, err := xml.Marshal(tagging{Tags: []tag{{Key: ownerTag, Value: owner}}})
	if err != nil {
		return fmt.Errorf("encode tags: %w", err)
	}
	_, err = c.do(ctx, http.MethodPut, "/"+bucket+"?tagging", body, typeXML, nil)
	return err
}

type tagging struct {
	XMLName xml.Name `xml:"Tagging"`
	Tags    []tag    `xml:"TagSet>Tag"`
}

type tag struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

// BucketEmpty reports whether the bucket holds no objects.
func (c *Client) BucketEmpty(ctx context.Context, bucket string) (bool, error) {
	body, err := c.do(ctx, http.MethodGet, "/"+bucket+"?list-type=2&max-keys=1", nil, "", nil)
	if err != nil {
		return false, err
	}
	var listing struct {
		KeyCount int `xml:"KeyCount"`
	}
	if err := xml.Unmarshal(body, &listing); err != nil {
		return false, fmt.Errorf("decode listing: %w", err)
	}
	return listing.KeyCount == 0, nil
}

// DeleteBucket deletes the bucket with every object and unfinished upload in it.
func (c *Client) DeleteBucket(ctx context.Context, bucket string) error {
	_, err := c.do(ctx, http.MethodDelete, "/"+bucket, nil, "", http.Header{headerForce: {"true"}})
	if refused, ok := errors.AsType[*Error](err); ok && refused.Code == codeNoSuchBucket {
		return nil
	}
	return err
}

// Usage is the bytes each bucket stores as the pool's scanner last counted them, and when it did; a
// bucket the scanner has not counted is missing, and a pool that never finished counting has a zero
// Updated.
type Usage struct {
	Sizes   map[string]int64
	Updated time.Time
}

// BucketUsage reads every bucket's size in one call. RustFS sends about 1 KB per bucket, so the
// answer is decoded one bucket at a time instead of held whole.
func (c *Client) BucketUsage(ctx context.Context) (Usage, error) {
	resp, err := c.send(ctx, http.MethodGet, adminPrefix+"/datausageinfo", nil, "", nil)
	if err != nil {
		return Usage{}, err
	}
	defer resp.Body.Close()
	usage, err := decodeUsage(json.NewDecoder(resp.Body))
	if err != nil {
		return Usage{}, fmt.Errorf("decode usage: %w", err)
	}
	return usage, nil
}

func decodeUsage(decoder *json.Decoder) (Usage, error) {
	usage := Usage{Sizes: map[string]int64{}}
	if err := expectDelim(decoder, '{'); err != nil {
		return Usage{}, err
	}
	for decoder.More() {
		field, err := decoder.Token()
		if err != nil {
			return Usage{}, err
		}
		switch field {
		case "last_update":
			var updated *struct {
				Seconds int64 `json:"secs_since_epoch"`
				Nanos   int64 `json:"nanos_since_epoch"`
			}
			if err := decoder.Decode(&updated); err != nil {
				return Usage{}, err
			}
			if updated != nil {
				usage.Updated = time.Unix(updated.Seconds, updated.Nanos)
			}
		case "buckets_usage":
			if err := decodeSizes(decoder, usage.Sizes); err != nil {
				return Usage{}, err
			}
		default:
			if err := decoder.Decode(&json.RawMessage{}); err != nil {
				return Usage{}, err
			}
		}
	}
	return usage, nil
}

func decodeSizes(decoder *json.Decoder, sizes map[string]int64) error {
	if err := expectDelim(decoder, '{'); err != nil {
		return err
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		bucket, ok := token.(string)
		if !ok {
			return fmt.Errorf("%w: bucket name %v", errUsageShape, token)
		}
		var entry struct {
			Size int64 `json:"size"`
		}
		if err := decoder.Decode(&entry); err != nil {
			return err
		}
		sizes[bucket] = entry.Size
	}
	_, err := decoder.Token()
	return err
}

func expectDelim(decoder *json.Decoder, want json.Delim) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token != want {
		return fmt.Errorf("%w: want %v, got %v", errUsageShape, want, token)
	}
	return nil
}

// SetLifecycle makes the bucket expire exactly rules and abort uploads left unfinished for
// abortUploadDays.
func (c *Client) SetLifecycle(ctx context.Context, bucket string, rules []locov1alpha1.BucketExpiryRule) error {
	config := lifecycleConfiguration{Rules: []lifecycleRule{{
		ID:          abortRuleID,
		Status:      ruleEnabled,
		AbortUpload: &abortUpload{DaysAfterInitiation: abortUploadDays},
	}}}
	for i, rule := range rules {
		config.Rules = append(config.Rules, lifecycleRule{
			ID:         fmt.Sprintf(ruleIDFormat, i),
			Prefix:     rule.Prefix,
			Status:     ruleEnabled,
			Expiration: &lifecycleExpiration{Days: rule.Days},
		})
	}
	body, err := xml.Marshal(config)
	if err != nil {
		return fmt.Errorf("encode lifecycle: %w", err)
	}
	_, err = c.do(ctx, http.MethodPut, "/"+bucket+"?lifecycle", body, typeXML, nil)
	return err
}

type lifecycleConfiguration struct {
	XMLName xml.Name        `xml:"LifecycleConfiguration"`
	Rules   []lifecycleRule `xml:"Rule"`
}

type lifecycleRule struct {
	ID          string               `xml:"ID"`
	Prefix      string               `xml:"Filter>Prefix"`
	Status      string               `xml:"Status"`
	Expiration  *lifecycleExpiration `xml:"Expiration,omitempty"`
	AbortUpload *abortUpload         `xml:"AbortIncompleteMultipartUpload,omitempty"`
}

type lifecycleExpiration struct {
	Days int32 `xml:"Days"`
}

type abortUpload struct {
	DaysAfterInitiation int32 `xml:"DaysAfterInitiation"`
}

// PutPolicy stores the canned policy name, which allows object reads, deletes, listing and aborting
// uploads on bucket and nothing else, and with writes also object writes and multipart uploads.
func (c *Client) PutPolicy(ctx context.Context, name, bucket string, writes bool) error {
	bucketARN := fmt.Sprintf(bucketARNFormat, bucket)
	actions := []string{
		"s3:GetObject", "s3:DeleteObject", "s3:ListBucket", "s3:GetBucketLocation",
		"s3:AbortMultipartUpload", "s3:ListMultipartUploadParts", "s3:ListBucketMultipartUploads",
	}
	if writes {
		// RustFS checks s3:PutObject for PutObject, CopyObject, every multipart write and object tags.
		actions = append(actions, "s3:PutObject")
	}
	document := policyDocument{
		Version: policyVersion,
		Statement: []policyStatement{{
			Effect:   statementAllow,
			Action:   actions,
			Resource: []string{bucketARN, bucketARN + "/*"},
		}},
	}
	body, err := json.Marshal(document)
	if err != nil {
		return fmt.Errorf("encode policy: %w", err)
	}
	target := adminPrefix + "/add-canned-policy?" + url.Values{"name": {name}}.Encode()
	_, err = c.do(ctx, http.MethodPut, target, body, typeJSON, nil)
	return err
}

type policyDocument struct {
	Version   string            `json:"Version"`
	Statement []policyStatement `json:"Statement"`
}

type policyStatement struct {
	Effect   string   `json:"Effect"`
	Action   []string `json:"Action"`
	Resource []string `json:"Resource"`
}

// RemovePolicy deletes the canned policy; a missing one is already gone.
func (c *Client) RemovePolicy(ctx context.Context, name string) error {
	target := adminPrefix + "/remove-canned-policy?" + url.Values{"name": {name}}.Encode()
	_, err := c.do(ctx, http.MethodDelete, target, nil, "", nil)
	if notFound(err) {
		return nil
	}
	return err
}

// PutUser creates the user or replaces its secret key.
func (c *Client) PutUser(ctx context.Context, accessKey, secretKey string) error {
	body, err := json.Marshal(map[string]string{"secretKey": secretKey, "status": enabled})
	if err != nil {
		return fmt.Errorf("encode user: %w", err)
	}
	target := adminPrefix + "/add-user?" + url.Values{"accessKey": {accessKey}}.Encode()
	_, err = c.do(ctx, http.MethodPut, target, body, typeJSON, nil)
	return err
}

// RemoveUser deletes the user, which also leaves its group; its keys stop working at once.
func (c *Client) RemoveUser(ctx context.Context, accessKey string) error {
	target := adminPrefix + "/remove-user?" + url.Values{"accessKey": {accessKey}}.Encode()
	_, err := c.do(ctx, http.MethodDelete, target, nil, "", nil)
	if notFound(err) {
		return nil
	}
	return err
}

// AddGroupMembers adds the users to the group, creating it when it does not exist.
func (c *Client) AddGroupMembers(ctx context.Context, group string, members []string) error {
	return c.updateGroup(ctx, group, members, false)
}

// RemoveGroup deletes the group, which must have no members left.
func (c *Client) RemoveGroup(ctx context.Context, group string) error {
	err := c.updateGroup(ctx, group, []string{}, true)
	if notFound(err) {
		return nil
	}
	return err
}

func (c *Client) updateGroup(ctx context.Context, group string, members []string, remove bool) error {
	body, err := json.Marshal(map[string]any{
		groupField: group, "members": members, "groupStatus": enabled, "isRemove": remove,
	})
	if err != nil {
		return fmt.Errorf("encode group: %w", err)
	}
	_, err = c.do(ctx, http.MethodPut, adminPrefix+"/update-group-members", body, typeJSON, nil)
	return err
}

// Group is a group's users and the canned policies its users hold, comma-separated.
type Group struct {
	Members []string `json:"members"`
	Policy  string   `json:"policy"`
}

// Group describes the group; a missing group has no members and no policy.
func (c *Client) Group(ctx context.Context, name string) (Group, error) {
	target := adminPrefix + "/group?" + url.Values{groupField: {name}}.Encode()
	body, err := c.do(ctx, http.MethodGet, target, nil, "", nil)
	if notFound(err) {
		return Group{}, nil
	}
	if err != nil {
		return Group{}, err
	}
	var group Group
	if err := json.Unmarshal(body, &group); err != nil {
		return Group{}, fmt.Errorf("decode group: %w", err)
	}
	return group, nil
}

// SetGroupPolicy makes the canned policy the only one the group's users hold; it takes effect on
// their next request.
func (c *Client) SetGroupPolicy(ctx context.Context, group, policy string) error {
	query := url.Values{"policyName": {policy}, "userOrGroup": {group}, "isGroup": {"true"}}
	_, err := c.do(ctx, http.MethodPut, adminPrefix+"/set-user-or-group-policy?"+query.Encode(), nil, "", nil)
	return err
}

// do sends a request to path, which carries its query already encoded, and returns the answer's body.
func (c *Client) do(
	ctx context.Context,
	method, path string,
	body []byte,
	contentType string,
	header http.Header,
) ([]byte, error) {
	resp, err := c.send(ctx, method, path, body, contentType, header)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	return respBody, nil
}

// send sends a request and returns the answer for its caller to read and close; an error status
// closes it.
func (c *Client) send(
	ctx context.Context,
	method, path string,
	body []byte,
	contentType string,
	header http.Header,
) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	maps.Copy(req.Header, header)
	if contentType != "" {
		req.Header.Set(headerType, contentType)
		digest := md5.Sum(body) //nolint:gosec // S3 requires Content-MD5 on lifecycle writes.
		req.Header.Set(headerMD5, base64.StdEncoding.EncodeToString(digest[:]))
	}
	sum := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(sum[:])
	req.Header.Set(headerSHA256, payloadHash)
	err = c.signer.SignHTTP(ctx, c.creds, req, payloadHash, signingService, c.region, time.Now())
	if err != nil {
		return nil, fmt.Errorf("sign request: %w", err)
	}
	resp, err := c.http.Do(req)
	if failed, ok := errors.AsType[*url.Error](err); ok {
		// The request URL can hold an access key; keep only why it failed.
		return nil, fmt.Errorf("reach rustfs: %w", failed.Err)
	}
	if err != nil {
		return nil, fmt.Errorf("reach rustfs: %w", err)
	}
	if resp.StatusCode < http.StatusMultipleChoices {
		return resp, nil
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	return nil, responseError(resp.StatusCode, respBody)
}

func responseError(status int, body []byte) *Error {
	var s3 struct {
		Code string `xml:"Code"`
	}
	if xml.Unmarshal(body, &s3) != nil || s3.Code == "" {
		return &Error{Status: status}
	}
	if !errorCode.MatchString(s3.Code) {
		return &Error{Status: status, Code: unknownCode}
	}
	return &Error{Status: status, Code: s3.Code}
}
