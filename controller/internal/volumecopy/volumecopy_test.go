package volumecopy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	testRepository = "environment/volume"
	testKey        = "an installation secret"
)

var testTime = time.Date(2027, time.January, 4, 3, 30, 0, 0, time.UTC)

func testRunner(t *testing.T, store string) *Runner {
	t.Helper()
	t.Parallel()
	return newRunner(t, store)
}

func newRunner(t *testing.T, store string) *Runner {
	t.Helper()
	return &Runner{
		Store: store, Repository: testRepository, Password: mustPassword(t, testKey, testRepository), Time: testTime,
		Source: t.TempDir(), Scratch: t.TempDir(), OpenTimeout: openTimeout,
	}
}

func mustPassword(t *testing.T, key, repository string) string {
	t.Helper()
	password, err := Password(key, repository)
	if err != nil {
		t.Fatal(err)
	}
	return password
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustCopy(t *testing.T, r *Runner) []locov1alpha1.VolumeCopy {
	t.Helper()
	result := r.Run(t.Context())
	if result.Failure != "" {
		t.Fatalf("copy failed: %+v", result)
	}
	return result.Copies
}

func TestRunKeepsTheLastCopiesOldestFirst(t *testing.T) {
	r := testRunner(t, t.TempDir())
	ids := make([]string, 0, Kept+1)
	for i := range Kept + 1 {
		write(t, filepath.Join(r.Source, "rows"), strings.Repeat("x", i+1))
		r.Time = testTime.AddDate(0, 0, i)
		copies := mustCopy(t, r)
		newest := copies[len(copies)-1]
		if newest.SizeBytes != int64(i+1) || !newest.Time.Time.Equal(r.Time) {
			t.Fatalf("copy %d = %+v, want %d bytes of %s", i, newest, i+1, r.Time)
		}
		ids = append(ids, newest.ID)
		got := make([]string, 0, len(copies))
		for _, c := range copies {
			got = append(got, c.ID)
		}
		if want := ids[max(0, len(ids)-Kept):]; !slices.Equal(got, want) {
			t.Fatalf("copies after run %d = %v, want %v", i, got, want)
		}
	}
}

func TestACopyRestoresTheFilesWithoutLostAndFound(t *testing.T) {
	r := testRunner(t, t.TempDir())
	write(t, filepath.Join(r.Source, "rows"), "saved")
	if err := os.Mkdir(filepath.Join(r.Source, "lost+found"), 0o700); err != nil {
		t.Fatal(err)
	}
	copies := mustCopy(t, r)
	target := t.TempDir()
	if _, err := r.restic(t.Context(), "restore", copies[0].ID+":"+r.Source, "--target", target); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := os.ReadFile(filepath.Join(target, "rows"))
	if err != nil || string(rows) != "saved" || len(entries) != 1 {
		t.Fatalf("restored %v with rows %q, %v", entries, rows, err)
	}
}

func TestEachVolumeHasItsOwnPassword(t *testing.T) {
	store := t.TempDir()
	r := testRunner(t, store)
	mustCopy(t, r)
	stored := os.DirFS(filepath.Join(store, testRepository))
	if err := os.CopyFS(filepath.Join(store, "environment", "other"), stored); err != nil {
		t.Fatal(err)
	}
	r.Repository = "environment/other"
	r.Password = mustPassword(t, testKey, r.Repository)
	if result := r.Run(t.Context()); result.Failure != FailureWrongKey {
		t.Fatalf("one volume's password opened another's repository: %+v", result)
	}
}

func TestAnotherInstallationSecretIsReported(t *testing.T) {
	r := testRunner(t, t.TempDir())
	mustCopy(t, r)
	r.Password = mustPassword(t, "another secret", testRepository)
	if result := r.Run(t.Context()); result.Failure != FailureWrongKey {
		t.Fatalf("result = %+v, want %s", result, FailureWrongKey)
	}
}

func TestACopyThatMissesFilesDoesNotCount(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every file")
	}
	r := testRunner(t, t.TempDir())
	write(t, filepath.Join(r.Source, "rows"), "saved")
	before := mustCopy(t, r)
	hidden := filepath.Join(r.Source, "hidden")
	write(t, hidden, "unreadable")
	if err := os.Chmod(hidden, 0); err != nil {
		t.Fatal(err)
	}
	if result := r.Run(t.Context()); result.Failure != FailureUnreadable {
		t.Fatalf("result = %+v, want %s", result, FailureUnreadable)
	}
	after, err := r.copies(t.Context())
	if err != nil || !slices.Equal(after, before) {
		t.Fatalf("copies = %v, %v, want %v", after, err, before)
	}
	if stored := mustSnapshots(t, r); len(stored) != 2 {
		t.Fatalf("the store holds %v, want the complete and the incomplete copy", stored)
	}
	if err = os.Chmod(hidden, 0o600); err != nil {
		t.Fatal(err)
	}
	r.Time = testTime.AddDate(0, 0, 1)
	if copies := mustCopy(t, r); len(copies) != 2 || copies[0] != before[0] || len(mustSnapshots(t, r)) != 2 {
		t.Fatalf("copies = %v in %v, want the next run to remove the incomplete one", copies, mustSnapshots(t, r))
	}
}

func mustSnapshots(t *testing.T, r *Runner) []snapshot {
	t.Helper()
	stored, err := r.snapshots(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestRetriesDoNotPushOutTheDailyCopies(t *testing.T) {
	r := testRunner(t, t.TempDir())
	for day := range Kept {
		r.Time = testTime.AddDate(0, 0, day)
		mustCopy(t, r)
	}
	for range 2 {
		r.Time = r.Time.Add(time.Hour)
		mustCopy(t, r)
	}
	copies, err := r.copies(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(copies) != Kept || !copies[0].Time.Time.Equal(testTime) || !copies[Kept-1].Time.Time.Equal(r.Time) {
		t.Fatalf("copies = %v, want the last one of each day", copies)
	}
}

func TestACopyCountsWhenOldOnesCannotBeRemoved(t *testing.T) {
	restic, err := exec.LookPath("restic")
	if err != nil {
		t.Fatal(err)
	}
	r := newRunner(t, t.TempDir())
	first := mustCopy(t, r)
	shim := t.TempDir()
	script := "#!/bin/sh\n[ \"$1 $2\" = 'forget --tag' ] && echo 'prune failed' >&2 && exit 1\n" +
		"exec " + restic + " \"$@\"\n"
	if err = os.WriteFile(filepath.Join(shim, "restic"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	r.Time = testTime.Add(time.Hour)
	result := r.Run(t.Context())
	if result.Failure != "" || !strings.Contains(result.Detail, "prune failed") {
		t.Fatalf("result = %+v, want a copy and why the old one stays", result)
	}
	if len(result.Copies) != 2 || result.Copies[0] != first[0] {
		t.Fatalf("copies = %v, want what the store holds", result.Copies)
	}
}

func TestNoCopyWithoutAPassword(t *testing.T) {
	store := t.TempDir()
	r := testRunner(t, store)
	r.Password = ""
	result := r.Run(t.Context())
	entries, err := os.ReadDir(store)
	if result.Failure == "" || err != nil || len(entries) != 0 {
		t.Fatalf("result = %+v, store holds %v, %v", result, entries, err)
	}
}

// s3Error serves a store that answers every request the filter selects with one S3 error.
func s3Error(t *testing.T, code string, status int, selects func(*http.Request) bool) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		answer, httpStatus := code, status
		if !selects(req) {
			answer, httpStatus = "NoSuchKey", http.StatusNotFound
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(httpStatus)
		fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", answer, answer)
	}))
	t.Cleanup(server.Close)
	return "s3:" + server.URL + "/backups"
}

func TestStoreFailuresHaveAReason(t *testing.T) {
	everything := func(*http.Request) bool { return true }
	writes := func(req *http.Request) bool { return req.Method == http.MethodPut }
	for name, test := range map[string]struct {
		store string
		want  Failure
	}{
		"refused keys": {s3Error(t, "InvalidAccessKeyId", http.StatusForbidden, everything), FailureRefused},
		"full bucket":  {s3Error(t, "QuotaExceeded", http.StatusForbidden, writes), FailureFull},
	} {
		t.Run(name, func(t *testing.T) {
			result := testRunner(t, test.store).Run(t.Context())
			if result.Failure != test.want || result.Detail == "" {
				t.Fatalf("result = %+v, want %s with restic's words", result, test.want)
			}
		})
	}
}

func TestAStoreThatDoesNotAnswerFailsAtTheOpenTimeout(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	store := "s3:" + server.URL + "/backups"
	server.Close()
	r := testRunner(t, store)
	r.OpenTimeout = 2 * time.Second
	started := time.Now()
	result := r.Run(t.Context())
	if result.Failure != FailureUnreachable || time.Since(started) > 30*time.Second {
		t.Fatalf("result after %s = %+v, want %s", time.Since(started), result, FailureUnreachable)
	}
}

func TestAResultFitsATerminationMessage(t *testing.T) {
	// JSON writes this character as six bytes.
	result := Result{Detail: strings.Repeat("<", messageLen) + "the cause", Failure: FailureUnreachable}
	for range Kept {
		result.Copies = append(result.Copies, locov1alpha1.VolumeCopy{
			ID: strings.Repeat("f", 64), Time: metav1.Now(), SizeBytes: 1 << 50,
		})
	}
	message := encode(result)
	var decoded Result
	if err := json.Unmarshal(message, &decoded); err != nil || len(message) > messageLen {
		t.Fatalf("result takes %d bytes, %v", len(message), err)
	}
	if decoded.Failure != FailureUnreachable || len(decoded.Copies) != Kept ||
		!strings.HasSuffix(decoded.Detail, "<the cause") {
		t.Fatalf("decoded = %+v, want everything but the start of the detail", decoded)
	}
}

func TestMain(m *testing.M) {
	if _, err := exec.LookPath("restic"); err != nil {
		fmt.Fprintln(os.Stderr, "these tests run the restic that mise.toml pins; run them through mise:", err)
		os.Exit(1)
	}
	for name, value := range map[string]string{
		"AWS_ACCESS_KEY_ID": "access", "AWS_SECRET_ACCESS_KEY": "secret", "AWS_DEFAULT_REGION": "us-east-1",
	} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
	os.Exit(m.Run())
}
