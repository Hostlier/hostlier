package cloudsdk

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

func TestMemoryReadsStayInsideGrantAndSignS3Paths(t *testing.T) {
	const key, secret = "test-key", "test-secret"
	data := []byte{4, 0, 9, 255}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("memory reader must only issue GETs")
		}
		switch r.URL.EscapedPath() {
		case "/memory/webdav/library/files/folder/caf%C3%A9%20%23%3F.json", "/memory/webdav/library/files/redirect":
			user, pass, ok := r.BasicAuth()
			if !ok || user != key || pass != secret {
				t.Error("invalid WebDAV grant")
			}
		case "/memory/s3/library/files/folder/caf%C3%A9%20%23%3F.json":
			at, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
			if err != nil {
				t.Error(err)
			}
			review := r.Clone(r.Context())
			review.Header = make(http.Header)
			payload := r.Header.Get("X-Amz-Content-Sha256")
			review.Header.Set("X-Amz-Content-Sha256", payload)
			err = v4.NewSigner().SignHTTP(r.Context(), aws.Credentials{AccessKeyID: key, SecretAccessKey: secret}, review, payload, "s3", "us-east-1", at, func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true })
			if err != nil || review.Header.Get("Authorization") != r.Header.Get("Authorization") {
				t.Errorf("memory S3 request differs from AWS signing: %v", err)
			}
		default:
			t.Errorf("unexpected memory request %s", r.URL.RequestURI())
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/redirect") {
			http.Redirect(w, r, "/outside", http.StatusFound)
			return
		}
		w.Write(data)
	}))
	defer server.Close()
	file := filepath.Join(t.TempDir(), "grant.json")
	grant, _ := json.Marshal(map[string]string{
		"controller": server.URL, "webdavPath": "/memory/webdav/library/files/", "username": key, "password": secret,
		"s3EndpointPath": "/memory/s3/library", "bucket": "files", "region": "us-east-1", "accessKeyId": key, "secretAccessKey": secret,
	})
	if err := os.WriteFile(file, grant, 0600); err != nil {
		t.Fatal(err)
	}
	options := MemoryOptions{GrantFile: file, HTTPClient: server.Client()}
	reader, err := OpenMemory(options)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := reader.ReadFile(t.Context(), "folder/café #?.json"); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("WebDAV read: %v %v", got, err)
	}
	if _, err := reader.ReadFile(t.Context(), "../outside"); err == nil {
		t.Fatal("accepted path outside grant")
	}
	var response *MemoryReadError
	if _, err := reader.ReadFile(t.Context(), "redirect"); !errors.As(err, &response) || response.StatusCode != 302 {
		t.Fatalf("invalid redirect result: %v", err)
	}
	options.Protocol = "s3"
	s3, err := OpenMemory(options)
	if err != nil {
		t.Fatal(err)
	}
	body, err := s3.OpenFile(t.Context(), "folder/café #?.json")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	if got, err := io.ReadAll(body); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("S3 stream: %v %v", got, err)
	}
	options.ControllerURL = "https://other.test"
	if _, err := OpenMemory(options); err == nil {
		t.Fatal("opened grant against a different controller")
	}
}
