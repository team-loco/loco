package controller

import (
	"cmp"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testBucketName    = "uploads"
	testCurrentKey    = "current"
	fakeRootAccessKey = "fake-root"
	fakeRootSecretKey = "fake-root-secret"
	fakeAdminPrefix   = "/rustfs/admin/v3/"
	// fakeTrue is how RustFS spells a true flag in headers and queries.
	fakeTrue  = "true"
	usageCall = "GET datausageinfo"
)

// fakeRustFS answers the S3 and admin requests the controller sends the way RustFS 1.0.7 was
// recorded answering them, and keeps what they set so tests can read it.
type fakeRustFS struct {
	mu sync.Mutex
	// root is the access key every request must be signed with.
	root      string
	buckets   map[string]fakeBucket
	policies  map[string]string
	users     map[string]string
	groups    map[string]*fakeGroup
	calls     []string
	failCalls map[string]bool
	// rivalOwner, when set, wins every owner tag written: it stands for a concurrent claim.
	rivalOwner string
	// counted is when the usage read says the scanner last counted, as RustFS's last_update.
	counted time.Time
	// tagPause holds the next owner tag write; see pauseTagWrite.
	tagPause *fakePause
}

type fakePause struct {
	reached, release chan struct{}
}

type fakeBucket struct {
	lifecycle string
	owner     string
	objects   int
	// size is what the usage read reports; a bucket with a negative size is not counted yet.
	size int64
}

type fakeGroup struct {
	members []string
	policy  string
}

func newFakeRustFS(tb testing.TB) (*fakeRustFS, string) {
	tb.Helper()
	fake := &fakeRustFS{
		root:    fakeRootAccessKey,
		buckets: map[string]fakeBucket{}, policies: map[string]string{},
		users: map[string]string{}, groups: map[string]*fakeGroup{}, failCalls: map[string]bool{},
		counted: bucketStart,
	}
	server := httptest.NewServer(fake)
	tb.Cleanup(server.Close)
	return fake, server.URL
}

func (f *fakeRustFS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if pause := f.takeTagPause(r); pause != nil {
		close(pause.reached)
		<-pause.release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !strings.Contains(r.Header.Get("Authorization"), "Credential="+f.root+"/") {
		s3Error(w, http.StatusForbidden, "AccessDenied")
		return
	}
	query := r.URL.Query()
	if admin, ok := strings.CutPrefix(r.URL.Path, fakeAdminPrefix); ok {
		call := r.Method + " " + admin
		f.calls = append(f.calls, call)
		if f.failCalls[call] {
			s3Error(w, http.StatusServiceUnavailable, "SlowDown")
			return
		}
		f.admin(w, call, query, body)
		return
	}
	bucket := strings.Trim(r.URL.Path, "/")
	call := r.Method + " bucket"
	if i := slices.IndexFunc([]string{"lifecycle", "tagging", "list-type"}, query.Has); i >= 0 {
		call = fmt.Sprintf("%s?%s", call, []string{"lifecycle", "tagging", "list-type"}[i])
	}
	f.calls = append(f.calls, call)
	if f.failCalls[call] {
		s3Error(w, http.StatusServiceUnavailable, "SlowDown")
		return
	}
	state, exists := f.buckets[bucket]
	switch call {
	case "PUT bucket?lifecycle":
		if r.Header.Get("Content-MD5") == "" {
			s3Error(w, http.StatusBadRequest, "MissingContentMD5")
			return
		}
		state.lifecycle = string(body)
		f.buckets[bucket] = state
	case "PUT bucket?tagging":
		var tags struct {
			Tags []struct {
				Key   string `xml:"Key"`
				Value string `xml:"Value"`
			} `xml:"TagSet>Tag"`
		}
		ownerOnly := xml.Unmarshal(body, &tags) == nil && len(tags.Tags) == 1 && tags.Tags[0].Key == "loco-resource-id"
		if !exists || !ownerOnly {
			s3Error(w, http.StatusBadRequest, "InvalidTag")
			return
		}
		state.owner = cmp.Or(f.rivalOwner, tags.Tags[0].Value)
		f.buckets[bucket] = state
	case "GET bucket?tagging":
		switch {
		case !exists:
			s3Error(w, http.StatusNotFound, "NoSuchBucket")
		case state.owner == "":
			s3Error(w, http.StatusNotFound, "NoSuchTagSet")
		default:
			const tags = "<Tagging><TagSet><Tag><Key>loco-resource-id</Key><Value>%s</Value></Tag></TagSet></Tagging>"
			_, _ = fmt.Fprintf(w, tags, state.owner)
		}
	case "GET bucket?list-type":
		_, _ = fmt.Fprintf(w, "<ListBucketResult><KeyCount>%d</KeyCount></ListBucketResult>", min(state.objects, 1))
	case "PUT bucket":
		if exists {
			s3Error(w, http.StatusConflict, "BucketAlreadyOwnedByYou")
			return
		}
		f.buckets[bucket] = state
	case "DELETE bucket":
		if !exists {
			s3Error(w, http.StatusNotFound, "NoSuchBucket")
			return
		}
		if r.Header.Get("X-Rustfs-Force-Delete") != fakeTrue {
			s3Error(w, http.StatusConflict, "BucketNotEmpty")
			return
		}
		delete(f.buckets, bucket)
		w.WriteHeader(http.StatusNoContent)
	default:
		s3Error(w, http.StatusNotImplemented, "NotImplemented")
	}
}

func (f *fakeRustFS) admin(w http.ResponseWriter, call string, query map[string][]string, body []byte) {
	get := func(name string) string {
		if values := query[name]; len(values) > 0 {
			return values[0]
		}
		return ""
	}
	switch call {
	case usageCall:
		usage := map[string]map[string]any{}
		for name, bucket := range f.buckets {
			if bucket.size >= 0 {
				usage[name] = map[string]any{"size": bucket.size, "objects_count": bucket.objects}
			}
		}
		counted := map[string]int64{
			"secs_since_epoch": f.counted.Unix(), "nanos_since_epoch": int64(f.counted.Nanosecond()),
		}
		_, _ = fmt.Fprintf(w, `{"last_update":%s,"buckets_count":%d,"buckets_usage":%s}`,
			mustJSON(counted), len(usage), mustJSON(usage))
	case "PUT add-canned-policy":
		f.policies[get("name")] = string(body)
	case "DELETE remove-canned-policy":
		if _, ok := f.policies[get("name")]; !ok {
			s3Error(w, http.StatusNotFound, "NoSuchCannedPolicy")
			return
		}
		delete(f.policies, get("name"))
	case "PUT add-user":
		var user struct {
			SecretKey string `json:"secretKey"`
			Status    string `json:"status"`
		}
		if json.Unmarshal(body, &user) != nil || user.Status != "enabled" {
			s3Error(w, http.StatusBadRequest, "InvalidArgument")
			return
		}
		f.users[get("accessKey")] = user.SecretKey
	case "DELETE remove-user":
		accessKey := get("accessKey")
		if _, ok := f.users[accessKey]; !ok {
			s3Error(w, http.StatusNotFound, "NoSuchResource")
			return
		}
		delete(f.users, accessKey)
		for _, group := range f.groups {
			group.members = slices.DeleteFunc(group.members, func(member string) bool { return member == accessKey })
		}
	case "PUT update-group-members":
		f.updateGroup(w, body)
	case "GET group":
		group, ok := f.groups[get("group")]
		if !ok {
			s3Error(w, http.StatusNotFound, "NoSuchResource")
			return
		}
		_, _ = fmt.Fprintf(w, `{"name":%q,"status":"enabled","members":%s,"policy":%q}`,
			get("group"), mustJSON(group.members), group.policy)
	case "PUT set-user-or-group-policy":
		group, ok := f.groups[get("userOrGroup")]
		switch {
		case get("isGroup") != fakeTrue:
			s3Error(w, http.StatusBadRequest, "InvalidArgument")
		case !ok:
			s3Error(w, http.StatusNotFound, "NoSuchResource")
		case f.policies[get("policyName")] == "":
			s3Error(w, http.StatusInternalServerError, "InternalError")
		default:
			group.policy = get("policyName")
		}
	default:
		s3Error(w, http.StatusNotImplemented, "NotImplemented")
	}
}

func (f *fakeRustFS) updateGroup(w http.ResponseWriter, body []byte) {
	var update struct {
		Group    string   `json:"group"`
		Members  []string `json:"members"`
		Status   string   `json:"groupStatus"`
		IsRemove bool     `json:"isRemove"`
	}
	if json.Unmarshal(body, &update) != nil || update.Status != "enabled" {
		s3Error(w, http.StatusBadRequest, "InvalidArgument")
		return
	}
	group, ok := f.groups[update.Group]
	switch {
	case update.IsRemove && !ok:
		s3Error(w, http.StatusNotFound, "NoSuchResource")
	case update.IsRemove && len(update.Members) == 0 && len(group.members) > 0:
		s3Error(w, http.StatusBadRequest, "GroupNotEmpty")
	case update.IsRemove && len(update.Members) == 0:
		delete(f.groups, update.Group)
	case update.IsRemove:
		group.members = slices.DeleteFunc(group.members, func(member string) bool {
			return slices.Contains(update.Members, member)
		})
	default:
		if !ok {
			group = &fakeGroup{}
			f.groups[update.Group] = group
		}
		for _, member := range update.Members {
			if _, exists := f.users[member]; !exists {
				s3Error(w, http.StatusNotFound, "NoSuchResource")
				return
			}
			if !slices.Contains(group.members, member) {
				group.members = append(group.members, member)
			}
		}
	}
}

func mustJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func s3Error(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", code)
}

// fakeState is what the pool holds: each bucket's lifecycle and size, each user's secret and each
// group's members and policy.
type fakeState struct {
	buckets  map[string]fakeBucket
	users    map[string]string
	groups   map[string]fakeGroup
	policies map[string]string
}

func (f *fakeRustFS) state() fakeState {
	f.mu.Lock()
	defer f.mu.Unlock()
	groups := map[string]fakeGroup{}
	for name, group := range f.groups {
		groups[name] = fakeGroup{members: slices.Sorted(slices.Values(group.members)), policy: group.policy}
	}
	return fakeState{
		buckets: maps.Clone(f.buckets), users: maps.Clone(f.users), groups: groups,
		policies: maps.Clone(f.policies),
	}
}

// takeCalls returns the requests the pool answered since the last call, as "METHOD path".
func (f *fakeRustFS) takeCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := f.calls
	f.calls = nil
	return calls
}

func (f *fakeRustFS) setFailing(call string, failing bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failCalls[call] = failing
}

// setSize makes the usage read report size for the bucket in a new publication; a negative size
// leaves it uncounted.
func (f *fakeRustFS) setSize(name string, size int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counted = f.counted.Add(time.Second)
	bucket := f.buckets[name]
	bucket.size = size
	f.buckets[name] = bucket
}

// setCounted makes the usage read say the scanner last counted at counted.
func (f *fakeRustFS) setCounted(counted time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counted = counted
}

// putBucket stands in for a bucket another resource, or nobody, created with objects in it.
func (f *fakeRustFS) putBucket(name, owner string, objects int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buckets[name] = fakeBucket{owner: owner, objects: objects}
}

// dropBucket removes a bucket and nothing else, as another resource's delete in progress leaves it.
func (f *fakeRustFS) dropBucket(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.buckets, name)
}

// pauseTagWrite holds the next owner tag write until release is called; reached closes when that
// write arrives.
func (f *fakeRustFS) pauseTagWrite() (reached <-chan struct{}, release func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pause := &fakePause{reached: make(chan struct{}), release: make(chan struct{})}
	f.tagPause = pause
	return pause.reached, sync.OnceFunc(func() { close(pause.release) })
}

func (f *fakeRustFS) takeTagPause(r *http.Request) *fakePause {
	f.mu.Lock()
	defer f.mu.Unlock()
	pause := f.tagPause
	if pause == nil || r.Method != http.MethodPut || !r.URL.Query().Has("tagging") {
		return nil
	}
	f.tagPause = nil
	return pause
}

func (f *fakeRustFS) setRival(owner string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rivalOwner = owner
}
