// Package rustfs speaks the parts of the S3 and RustFS admin APIs that set up one bucket.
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
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

const (
	adminPrefix     = "/rustfs/admin/v3"
	signingService  = "s3"
	maxErrorBody    = 512
	codeOwnedByYou  = "BucketAlreadyOwnedByYou"
	headerSHA256    = "X-Amz-Content-Sha256"
	headerMD5       = "Content-MD5"
	headerType      = "Content-Type"
	typeJSON        = "application/json"
	typeXML         = "application/xml"
	userEnabled     = "enabled"
	policyVersion   = "2012-10-17"
	statementAllow  = "Allow"
	ruleEnabled     = "Enabled"
	ruleIDFormat    = "expire-%d"
	bucketARNFormat = "arn:aws:s3:::%s"
)

// Client signs every request with one key pair, the server's root credentials.
type Client struct {
	endpoint string
	region   string
	creds    aws.Credentials
	signer   *v4.Signer
	http     *http.Client
}

// New returns a client for the server at endpoint, such as http://bucket.namespace.svc.
func New(endpoint, region, accessKey, secretKey string, httpClient *http.Client) *Client {
	return &Client{
		endpoint: strings.TrimSuffix(endpoint, "/"),
		region:   region,
		creds:    aws.Credentials{AccessKeyID: accessKey, SecretAccessKey: secretKey},
		signer:   v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true }),
		http:     httpClient,
	}
}

// Error is a response the server refused, with the S3 error code when it sent one.
type Error struct {
	Status int
	Code   string
	Body   string
}

func (e *Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("rustfs answered %d %s", e.Status, e.Code)
	}
	return fmt.Sprintf("rustfs answered %d: %s", e.Status, e.Body)
}

// CreateBucket creates the bucket, or does nothing when it already exists.
func (c *Client) CreateBucket(ctx context.Context, bucket string) error {
	_, err := c.do(ctx, http.MethodPut, "/"+bucket, nil, "")
	if refused, ok := errors.AsType[*Error](err); ok && refused.Code == codeOwnedByYou {
		return nil
	}
	return err
}

// ExpiryRule expires the objects under Prefix, every object when it is empty, Days after they were written.
type ExpiryRule struct {
	Prefix string
	Days   int32
}

// SetLifecycle makes the bucket's lifecycle configuration expire exactly rules; no rules removes it.
func (c *Client) SetLifecycle(ctx context.Context, bucket string, rules []ExpiryRule) error {
	target := "/" + bucket + "?lifecycle"
	if len(rules) == 0 {
		_, err := c.do(ctx, http.MethodDelete, target, nil, "")
		return err
	}
	config := lifecycleConfiguration{}
	for i, rule := range rules {
		config.Rules = append(config.Rules, lifecycleRule{
			ID:         fmt.Sprintf(ruleIDFormat, i),
			Prefix:     rule.Prefix,
			Status:     ruleEnabled,
			Expiration: lifecycleExpiration{Days: rule.Days},
		})
	}
	body, err := xml.Marshal(config)
	if err != nil {
		return fmt.Errorf("encode lifecycle: %w", err)
	}
	_, err = c.do(ctx, http.MethodPut, target, body, typeXML)
	return err
}

type lifecycleConfiguration struct {
	XMLName xml.Name        `xml:"LifecycleConfiguration"`
	Rules   []lifecycleRule `xml:"Rule"`
}

type lifecycleRule struct {
	ID         string              `xml:"ID"`
	Prefix     string              `xml:"Filter>Prefix"`
	Status     string              `xml:"Status"`
	Expiration lifecycleExpiration `xml:"Expiration"`
}

type lifecycleExpiration struct {
	Days int32 `xml:"Days"`
}

// PutObjectPolicy stores a canned policy that allows object reads, writes, deletes, listing and
// multipart uploads on bucket and nothing else.
func (c *Client) PutObjectPolicy(ctx context.Context, name, bucket string) error {
	bucketARN := fmt.Sprintf(bucketARNFormat, bucket)
	document := policyDocument{
		Version: policyVersion,
		Statement: []policyStatement{{
			Effect: statementAllow,
			Action: []string{
				"s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:ListBucket",
				"s3:AbortMultipartUpload", "s3:ListMultipartUploadParts", "s3:ListBucketMultipartUploads",
			},
			Resource: []string{bucketARN, bucketARN + "/*"},
		}},
	}
	body, err := json.Marshal(document)
	if err != nil {
		return fmt.Errorf("encode policy: %w", err)
	}
	target := adminPrefix + "/add-canned-policy?" + url.Values{"name": {name}}.Encode()
	_, err = c.do(ctx, http.MethodPut, target, body, typeJSON)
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

// User is a user the server holds and the policy attached to it.
type User struct {
	PolicyName string `json:"policyName"`
}

// ListUsers returns every user but root, by access key.
func (c *Client) ListUsers(ctx context.Context) (map[string]User, error) {
	body, err := c.do(ctx, http.MethodGet, adminPrefix+"/list-users", nil, "")
	if err != nil {
		return nil, err
	}
	users := map[string]User{}
	if err := json.Unmarshal(body, &users); err != nil {
		return nil, fmt.Errorf("decode users: %w", err)
	}
	return users, nil
}

// PutUser creates the user or replaces its secret key; its attached policy stays.
func (c *Client) PutUser(ctx context.Context, accessKey, secretKey string) error {
	body, err := json.Marshal(map[string]string{"secretKey": secretKey, "status": userEnabled})
	if err != nil {
		return fmt.Errorf("encode user: %w", err)
	}
	target := adminPrefix + "/add-user?" + url.Values{"accessKey": {accessKey}}.Encode()
	_, err = c.do(ctx, http.MethodPut, target, body, typeJSON)
	return err
}

// AttachPolicy attaches the canned policy to the user.
func (c *Client) AttachPolicy(ctx context.Context, policy, accessKey string) error {
	body, err := json.Marshal(map[string]any{"policies": []string{policy}, "user": accessKey})
	if err != nil {
		return fmt.Errorf("encode attachment: %w", err)
	}
	_, err = c.do(ctx, http.MethodPost, adminPrefix+"/idp/builtin/policy/attach", body, typeJSON)
	return err
}

// RemoveUser deletes the user; its keys stop working at once.
func (c *Client) RemoveUser(ctx context.Context, accessKey string) error {
	target := adminPrefix + "/remove-user?" + url.Values{"accessKey": {accessKey}}.Encode()
	_, err := c.do(ctx, http.MethodDelete, target, nil, "")
	return err
}

// do sends a request to path, which carries its query already encoded.
func (c *Client) do(ctx context.Context, method, path string, body []byte, contentType string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build %s %s: %w", method, path, err)
	}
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
		return nil, fmt.Errorf("sign %s %s: %w", method, path, err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read %s %s: %w", method, path, err)
	}
	if resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("%s %s: %w", method, path, responseError(resp.StatusCode, respBody))
	}
	return respBody, nil
}

func responseError(status int, body []byte) *Error {
	var s3 struct {
		Code string `xml:"Code"`
	}
	if xml.Unmarshal(body, &s3) == nil && s3.Code != "" {
		return &Error{Status: status, Code: s3.Code}
	}
	text := string(body)
	if len(text) > maxErrorBody {
		text = text[:maxErrorBody]
	}
	return &Error{Status: status, Body: text}
}
