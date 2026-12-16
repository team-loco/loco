// Package bucketobjects lists, links and deletes the objects of one Loco bucket through its
// region's public S3 endpoint, at the bucket's own host, with the bucket's application keys.
package bucketobjects

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

var (
	// ErrNotReady is a bucket that cannot serve yet: its endpoint does not answer, the bucket does
	// not exist on it yet, or it does not know the keys yet.
	ErrNotReady = errors.New("bucket not ready")
	// ErrNotFound is a key the bucket does not hold.
	ErrNotFound = errors.New("object not found")
)

// Bucket is one bucket under its region's S3 endpoint.
type Bucket struct {
	// Endpoint is the base URL that requests address the bucket under, as <name>.<endpoint host>.
	Endpoint        string
	Region          string
	Name            string
	AccessKeyID     string
	SecretAccessKey string
}

// Client reaches one bucket.
type Client struct {
	s3   *s3.Client
	name string
}

// New returns a client for bucket whose requests go through httpClient.
func New(httpClient *http.Client, bucket Bucket) *Client {
	client := s3.New(s3.Options{
		HTTPClient:   httpClient,
		Region:       bucket.Region,
		BaseEndpoint: aws.String(bucket.Endpoint),
		Credentials: credentials.NewStaticCredentialsProvider(
			bucket.AccessKeyID,
			bucket.SecretAccessKey,
			"",
		),
		RetryMaxAttempts:           1,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return &Client{s3: client, name: bucket.Name}
}

// Object is one object of a listing.
type Object struct {
	Key          string
	Size         int64
	LastModified time.Time
}

// Page is one page of a folder: its subfolders and its objects.
type Page struct {
	Folders   []string
	Objects   []Object
	NextToken string
}

// List lists up to limit entries of the folder prefix names, after the page token names.
func (c *Client) List(ctx context.Context, prefix, token string, limit int32) (Page, error) {
	input := &s3.ListObjectsV2Input{
		Bucket: aws.String(c.name), Prefix: aws.String(prefix), Delimiter: aws.String("/"), MaxKeys: aws.Int32(limit),
	}
	if token != "" {
		input.ContinuationToken = aws.String(token)
	}
	out, err := c.s3.ListObjectsV2(ctx, input)
	if err != nil {
		return Page{}, classify(err)
	}
	page := Page{NextToken: aws.ToString(out.NextContinuationToken)}
	for _, folder := range out.CommonPrefixes {
		page.Folders = append(page.Folders, aws.ToString(folder.Prefix))
	}
	folder := prefix[:strings.LastIndex(prefix, "/")+1]
	for _, object := range out.Contents {
		key := aws.ToString(object.Key)
		if key == folder {
			continue
		}
		page.Objects = append(page.Objects, Object{
			Key: key, Size: aws.ToInt64(object.Size), LastModified: aws.ToTime(object.LastModified),
		})
	}
	return page, nil
}

// Link returns a URL that downloads key without credentials for ttl.
func (c *Client) Link(ctx context.Context, key string, ttl time.Duration) (string, error) {
	if _, err := c.s3.HeadObject(
		ctx,
		&s3.HeadObjectInput{Bucket: aws.String(c.name), Key: aws.String(key)},
	); err != nil {
		return "", c.missing(ctx, err)
	}
	signed, err := s3.NewPresignClient(c.s3).PresignGetObject(
		ctx, &s3.GetObjectInput{Bucket: aws.String(c.name), Key: aws.String(key)}, s3.WithPresignExpires(ttl),
	)
	if err != nil {
		return "", err
	}
	return signed.URL, nil
}

// missing tells a missing bucket from a missing key after a 404, which a HEAD answers without
// the S3 error code that would say which.
func (c *Client) missing(ctx context.Context, err error) error {
	classified := classify(err)
	if !errors.Is(classified, ErrNotFound) {
		return classified
	}
	if _, bucketErr := c.s3.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(c.name)}); bucketErr != nil {
		return errors.Join(ErrNotReady, err)
	}
	return classified
}

// Delete deletes key; a key the bucket does not hold is deleted already.
func (c *Client) Delete(ctx context.Context, key string) error {
	_, err := c.s3.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(c.name), Key: aws.String(key)})
	return classify(err)
}

// notReadyCodes are the S3 errors of a bucket its cluster has not finished setting up.
var notReadyCodes = []string{"NoSuchBucket", "InvalidAccessKeyId", "AccessDenied", "SignatureDoesNotMatch"}

// classify maps a failed request to ErrNotReady or ErrNotFound where it means one, keeping the
// cause; the SDK's errors carry request ids, never the keys.
func classify(err error) error {
	if err == nil {
		return nil
	}
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		switch {
		case apiErr.ErrorCode() == "NoSuchKey" || apiErr.ErrorCode() == "NotFound":
			return errors.Join(ErrNotFound, err)
		case slices.Contains(notReadyCodes, apiErr.ErrorCode()):
			return errors.Join(ErrNotReady, err)
		}
	}
	if response, ok := errors.AsType[*awshttp.ResponseError](err); ok {
		switch status := response.HTTPStatusCode(); {
		case status == http.StatusNotFound:
			return errors.Join(ErrNotFound, err)
		case status == http.StatusForbidden || status >= http.StatusInternalServerError:
			return errors.Join(ErrNotReady, err)
		}
		return err
	}
	// No HTTP response: the endpoint did not answer or its name does not resolve yet.
	return errors.Join(ErrNotReady, err)
}
