package controller

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

const (
	testBucketName    = "uploads"
	testCurrentKey    = "current"
	fakeRootAccessKey = "fake-root"
	fakeAdminPrefix   = "/rustfs/admin/v3/"
)

// fakeRustFS answers the S3 and admin requests the controller sends with the bodies RustFS 1.0.7
// was recorded answering, and keeps what they set so tests can read it.
type fakeRustFS struct {
	mu sync.Mutex
	// root is the access key every request must be signed with.
	root      string
	buckets   map[string]bool
	policies  map[string]string
	users     map[string]fakeUser
	lifecycle map[string]string
	// failing answers every request with 500 while set.
	failing bool
}

type fakeUser struct {
	secret string
	policy string
}

func newFakeRustFS(t interface{ Cleanup(func()) }) (*fakeRustFS, string) {
	fake := &fakeRustFS{
		root:    fakeRootAccessKey,
		buckets: map[string]bool{}, policies: map[string]string{},
		users: map[string]fakeUser{}, lifecycle: map[string]string{},
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return fake, server.URL
}

func (f *fakeRustFS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if f.failing {
		s3Error(w, http.StatusInternalServerError, "InternalError")
		return
	}
	if !strings.Contains(r.Header.Get("Authorization"), "Credential="+f.root+"/") {
		s3Error(w, http.StatusForbidden, "AccessDenied")
		return
	}
	query := r.URL.Query()
	if admin, ok := strings.CutPrefix(r.URL.Path, fakeAdminPrefix); ok {
		f.admin(w, r.Method+" "+admin, query.Get("name"), query.Get("accessKey"), body)
		return
	}
	bucket := strings.Trim(r.URL.Path, "/")
	switch {
	case r.Method == http.MethodPut && query.Has("lifecycle"):
		if r.Header.Get("Content-MD5") == "" {
			s3Error(w, http.StatusBadRequest, "MissingContentMD5")
			return
		}
		f.lifecycle[bucket] = string(body)
	case r.Method == http.MethodDelete && query.Has("lifecycle"):
		delete(f.lifecycle, bucket)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPut:
		if f.buckets[bucket] {
			s3Error(w, http.StatusConflict, "BucketAlreadyOwnedByYou")
			return
		}
		f.buckets[bucket] = true
	default:
		s3Error(w, http.StatusNotImplemented, "NotImplemented")
	}
}

func (f *fakeRustFS) admin(w http.ResponseWriter, call, name, accessKey string, body []byte) {
	switch call {
	case "PUT add-canned-policy":
		f.policies[name] = string(body)
	case "PUT add-user":
		var user struct {
			SecretKey string `json:"secretKey"`
			Status    string `json:"status"`
		}
		if json.Unmarshal(body, &user) != nil || user.Status != "enabled" {
			s3Error(w, http.StatusBadRequest, "InvalidArgument")
			return
		}
		f.users[accessKey] = fakeUser{secret: user.SecretKey, policy: f.users[accessKey].policy}
	case "POST idp/builtin/policy/attach":
		var attach struct {
			Policies []string `json:"policies"`
			User     string   `json:"user"`
		}
		if json.Unmarshal(body, &attach) != nil || len(attach.Policies) != 1 {
			s3Error(w, http.StatusBadRequest, "InvalidArgument")
			return
		}
		user, ok := f.users[attach.User]
		if !ok || f.policies[attach.Policies[0]] == "" {
			s3Error(w, http.StatusNotFound, "NoSuchResource")
			return
		}
		user.policy = attach.Policies[0]
		f.users[attach.User] = user
		_, _ = fmt.Fprintf(w, `{"policiesAttached":[%q],"updatedAt":"2026-12-09T07:49:54Z"}`, user.policy)
	case "GET list-users":
		listed := map[string]map[string]string{}
		for key, user := range f.users {
			listed[key] = map[string]string{"policyName": user.policy, "status": "enabled"}
		}
		if err := json.NewEncoder(w).Encode(listed); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	case "DELETE remove-user":
		if _, ok := f.users[accessKey]; !ok {
			s3Error(w, http.StatusNotFound, "NoSuchResource")
			return
		}
		delete(f.users, accessKey)
	default:
		s3Error(w, http.StatusNotImplemented, "NotImplemented")
	}
}

func s3Error(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", code)
}

// state returns a copy of the users, with their secret and policy, and the bucket's lifecycle.
func (f *fakeRustFS) state(bucket string) (map[string]fakeUser, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.users), f.lifecycle[bucket]
}

func (f *fakeRustFS) setRoot(accessKey string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.root = accessKey
}

func (f *fakeRustFS) setFailing(failing bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failing = failing
}
