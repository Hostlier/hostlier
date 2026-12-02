// Package memory reads Hostlier memory file-storage exports, manages memory
// controller deployments and grants, and can start a local memory controller.
package memory

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	sdkproject "hostlier/packages/cloud-sdk-go/internal/project"
)

// Options opens one export with a private grant file. ControllerURL is
// needed only when the grant file has no controller origin.
type Options struct {
	GrantFile     string
	ControllerURL string
	Protocol      string // Empty selects WebDAV. Use "s3" for S3 exports.
	HTTPClient    *http.Client
}

// Client reads the files scoped to a single grant.
type Client struct {
	origin    url.URL
	basePath  string
	http      *http.Client
	authorize func(*http.Request)
}

var webdavExportPath = regexp.MustCompile(`^/memory/webdav/[a-z][a-z0-9-]{0,62}/[a-z][a-z0-9-]{0,62}/$`)
var memoryS3Path = regexp.MustCompile(`^/memory/s3/[a-z][a-z0-9-]{0,62}$`)
var memoryKeyName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Open loads a read client without a management credential or bundle.
func Open(options Options) (*Client, error) {
	if options.GrantFile == "" {
		return nil, errors.New("memory grant file is required")
	}
	file, err := os.Open(options.GrantFile)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
		return nil, errors.New("Hostlier memory grant must be a private regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, 8193))
	if err != nil {
		return nil, err
	}
	var grant struct {
		Controller, Username, Password, WebDAVPath                   string
		AccessKeyID, SecretAccessKey, S3EndpointPath, Bucket, Region string
	}
	if len(data) > 8192 || json.Unmarshal(data, &grant) != nil {
		return nil, errors.New("invalid Hostlier memory grant")
	}
	origin := grant.Controller
	if origin == "" {
		origin = options.ControllerURL
	}
	u, err := memoryOrigin(origin)
	if err != nil {
		return nil, err
	}
	if options.ControllerURL != "" {
		explicit, err := memoryOrigin(options.ControllerURL)
		if err != nil || explicit.Host != u.Host {
			return nil, errors.New("memory grant belongs to another controller")
		}
	}
	httpClient := options.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	transport := *httpClient
	transport.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := &Client{origin: *u, http: &transport}
	switch options.Protocol {
	case "", "webdav":
		if !webdavExportPath.MatchString(grant.WebDAVPath) || !memoryKeyName.MatchString(grant.Username) || grant.Password == "" {
			return nil, errors.New("invalid Hostlier WebDAV grant")
		}
		client.basePath = grant.WebDAVPath
		client.authorize = func(r *http.Request) { r.SetBasicAuth(grant.Username, grant.Password) }
	case "s3":
		if !memoryS3Path.MatchString(grant.S3EndpointPath) || !sdkproject.AppName.MatchString(grant.Bucket) || grant.Region != "us-east-1" || !memoryKeyName.MatchString(grant.AccessKeyID) || grant.SecretAccessKey == "" {
			return nil, errors.New("invalid Hostlier S3 grant")
		}
		client.basePath = grant.S3EndpointPath + "/" + grant.Bucket + "/"
		client.authorize = func(r *http.Request) { signMemoryS3Read(r, grant.AccessKeyID, grant.SecretAccessKey, time.Now()) }
	default:
		return nil, errors.New("memory protocol must be webdav or s3")
	}
	return client, nil
}

func memoryOrigin(origin string) (*url.URL, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawPath != "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("Hostlier memory requires an HTTPS controller origin")
	}
	return u, nil
}

// OpenFile streams one relative file path. Close the result when finished.
func (c *Client) OpenFile(ctx context.Context, path string) (io.ReadCloser, error) {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, "\\\x00") {
			return nil, errors.New("use a file path relative to the memory export")
		}
		parts[i] = strings.ReplaceAll(url.QueryEscape(part), "+", "%20")
	}
	u := c.origin
	u.Path = c.basePath + path
	u.RawPath = c.basePath + strings.Join(parts, "/")
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	c.authorize(request)
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, &ReadError{StatusCode: response.StatusCode}
	}
	return response.Body, nil
}

// ReadFile returns one file's bytes. Use OpenFile to stream large files.
func (c *Client) ReadFile(ctx context.Context, path string) ([]byte, error) {
	body, err := c.OpenFile(ctx, path)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return io.ReadAll(body)
}

// ReadError exposes HTTP failures without disclosing storage credentials.
type ReadError struct{ StatusCode int }

func (e *ReadError) Error() string {
	return fmt.Sprintf("Hostlier memory read failed (HTTP %d)", e.StatusCode)
}

// signMemoryS3Read signs the exact path-style, query-free GET sent to Hostlier.
func signMemoryS3Read(r *http.Request, key, secret string, now time.Time) {
	const emptyPayload = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	const signedHeaders = "host;x-amz-content-sha256;x-amz-date"
	timestamp := now.UTC().Format("20060102T150405Z")
	date := timestamp[:8]
	scope := date + "/us-east-1/s3/aws4_request"
	headers := "host:" + r.Host + "\nx-amz-content-sha256:" + emptyPayload + "\nx-amz-date:" + timestamp + "\n"
	canonical := strings.Join([]string{r.Method, r.URL.EscapedPath(), "", headers, signedHeaders, emptyPayload}, "\n")
	digest := sha256.Sum256([]byte(canonical))
	message := strings.Join([]string{"AWS4-HMAC-SHA256", timestamp, scope, hex.EncodeToString(digest[:])}, "\n")
	signingKey := []byte("AWS4" + secret)
	for _, part := range []string{date, "us-east-1", "s3", "aws4_request", message} {
		mac := hmac.New(sha256.New, signingKey)
		mac.Write([]byte(part))
		signingKey = mac.Sum(nil)
	}
	r.Header.Set("X-Amz-Content-Sha256", emptyPayload)
	r.Header.Set("X-Amz-Date", timestamp)
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+key+"/"+scope+", SignedHeaders="+signedHeaders+", Signature="+hex.EncodeToString(signingKey))
}
