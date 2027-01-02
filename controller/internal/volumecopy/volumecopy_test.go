package volumecopy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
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
		if want := ids[max(0, len(ids)-Kept):]; !slices.Equal(idsOf(copies), want) {
			t.Fatalf("copies after run %d = %v, want %v", i, idsOf(copies), want)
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

func TestRestoreBringsBackTheDisksFilesAndItsRootsMode(t *testing.T) {
	r := testRunner(t, t.TempDir())
	rows := filepath.Join(r.Source, "rows")
	write(t, rows, "chosen")
	if err := os.Chmod(r.Source, 0o710); err != nil { //nolint:gosec // The mode of a disk that a group uses.
		t.Fatal(err)
	}
	r.Copy = mustCopy(t, r)[0].ID
	write(t, rows, "newer")
	r.Time = testTime.AddDate(0, 0, 1)
	mustCopy(t, r)

	if err := os.Remove(rows); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(r.Source, 0o755); err != nil { //nolint:gosec // The mode of a new disk.
		t.Fatal(err)
	}
	if err := r.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(rows); err != nil || string(got) != "chosen" {
		t.Fatalf("restored %q, %v, want the chosen copy", got, err)
	}
	if info, err := os.Stat(r.Source); err != nil || info.Mode().Perm() != 0o710 {
		t.Fatalf("the root has %v, %v, want the copy's mode", info, err)
	}

	r.Copy = strings.Repeat("0", 64)
	if got := resultOf(t.Context(), r.Restore(t.Context())); got.Failure != FailureMissing {
		t.Fatalf("result = %+v, want %s", got, FailureMissing)
	}
	r.Repository = "environment/deleted"
	if got := resultOf(t.Context(), r.Restore(t.Context())); got.Failure != FailureMissing {
		t.Fatalf("result without a repository = %+v, want %s", got, FailureMissing)
	}
}

func TestPurgeDeletesEveryCopyAndItsFiles(t *testing.T) {
	store := t.TempDir()
	r := testRunner(t, store)
	for day := range 2 {
		write(t, filepath.Join(r.Source, "rows"), strings.Repeat("x", day+1))
		r.Time = testTime.AddDate(0, 0, day)
		mustCopy(t, r)
	}
	for range 2 {
		if err := r.Purge(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	stored, err := r.snapshots(t.Context())
	if err != nil || len(stored) != 0 {
		t.Fatalf("the store still lists %v, %v", stored, err)
	}
	packs, err := filepath.Glob(filepath.Join(store, testRepository, "data", "*", "*"))
	if err != nil || len(packs) != 0 {
		t.Fatalf("the store still holds %v, %v", packs, err)
	}
	r.Repository = "environment/never-copied"
	if err = r.Purge(t.Context()); err != nil {
		t.Fatalf("purge of a volume without copies: %v", err)
	}
}

func TestPurgeDeletesTheFilesAnEarlierRunLeft(t *testing.T) {
	store := t.TempDir()
	r := testRunner(t, store)
	write(t, filepath.Join(r.Source, "rows"), "saved")
	mustCopy(t, r)
	if _, err := r.restic(t.Context(), "forget", "--host", host, "--unsafe-allow-remove-all"); err != nil {
		t.Fatal(err)
	}
	if err := r.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	packs, err := filepath.Glob(filepath.Join(store, testRepository, "data", "*", "*"))
	if err != nil || len(packs) != 0 {
		t.Fatalf("the store still holds %v, %v", packs, err)
	}
}

func TestRestoreKeepsTheHolesOfAFile(t *testing.T) {
	r := testRunner(t, t.TempDir())
	const size = 64 << 20
	file := filepath.Join(r.Source, "sparse")
	write(t, file, "start")
	if err := os.Truncate(file, size); err != nil {
		t.Fatal(err)
	}
	r.Copy = mustCopy(t, r)[0].ID
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := r.Restore(t.Context()); err != nil {
		t.Fatal(err)
	}
	var stat syscall.Stat_t
	if err := syscall.Stat(file, &stat); err != nil {
		t.Fatal(err)
	}
	if used := stat.Blocks * 512; stat.Size != size || used > size/4 {
		t.Fatalf(
			"the restored file has %d bytes and uses %d of the disk, want %d with its holes",
			stat.Size,
			used,
			size,
		)
	}
}

func TestARestoreThatDoesNotFitSaysSo(t *testing.T) {
	r := newRunner(t, t.TempDir())
	bin := t.TempDir()
	// What restic 0.20.0 prints on a full disk.
	script := `#!/bin/sh
[ "$1" = restore ] || exit 0
echo "ignoring error for /volume/rows: write /volume/rows: no space left on device" >&2
echo "Fatal: There were 1 errors" >&2
exit 1`
	if err := os.WriteFile(
		filepath.Join(bin, "restic"),
		[]byte(script),
		0o700,
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if got := resultOf(t.Context(), r.Restore(t.Context())); got.Failure != FailureDiskFull {
		t.Fatalf("result = %+v, want %s", got, FailureDiskFull)
	}
}

// A restore reads the repository while the same volume's daily copy adds to it.
func TestACopyWaitsForAnotherReaderOfItsRepository(t *testing.T) {
	r := testRunner(t, t.TempDir())
	write(t, filepath.Join(r.Source, "rows"), "saved")
	mustCopy(t, r)
	input, stop := io.Pipe()
	reading := make(chan error, 1)
	go func() {
		reader := exec.CommandContext(t.Context(), "restic", "backup", "--stdin", "--host", "reader")
		reader.Env = append(os.Environ(), "RESTIC_REPOSITORY="+r.Store+"/"+r.Repository, "RESTIC_PASSWORD="+r.Password,
			"RESTIC_CACHE_DIR="+r.Scratch)
		reader.Stdin = input
		reading <- reader.Run()
	}()
	if _, err := stop.Write([]byte("held")); err != nil {
		t.Fatal(err)
	}
	locks := filepath.Join(r.Store, testRepository, "locks", "*")
	for {
		held, err := filepath.Glob(locks)
		if err != nil {
			t.Fatal(err)
		}
		if len(held) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.AfterFunc(3*time.Second, func() {
		if err := stop.Close(); err != nil {
			t.Error(err)
		}
	})
	r.Time = testTime.AddDate(0, 0, 1)
	mustCopy(t, r)
	if err := <-reading; err != nil {
		t.Fatal(err)
	}
}

// A first copy can be killed between the two files that make a repository.
func TestAHalfMadeRepositoryIsNoWrongKey(t *testing.T) {
	store := t.TempDir()
	r := testRunner(t, store)
	if err := r.open(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(store, testRepository, "config")); err != nil {
		t.Fatal(err)
	}
	if result := r.Run(t.Context()); result.Failure != FailureOther {
		t.Fatalf("result = %+v, want %s", result, FailureOther)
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
	incomplete := mustSnapshots(t, r)
	if len(incomplete) != 2 {
		t.Fatalf("the store holds %v, want the complete and the incomplete copy", incomplete)
	}
	if err := os.Chmod(hidden, 0o600); err != nil {
		t.Fatal(err)
	}
	r.Time = testTime.AddDate(0, 0, 1)
	result := r.Run(t.Context())
	if len(result.Copies) != 2 || result.Copies[0] != before[0] {
		t.Fatalf("result = %+v, want the two complete copies", result)
	}
	if len(result.Remove) != 1 || result.Remove[0] == before[0].ID {
		t.Fatalf("result = %+v, want the incomplete copy to be removed", result)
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

func idsOf(copies []locov1alpha1.VolumeCopy) []string {
	ids := make([]string, 0, len(copies))
	for _, c := range copies {
		ids = append(ids, c.ID)
	}
	return ids
}

func TestRetriesDoNotPushOutTheDailyCopies(t *testing.T) {
	r := testRunner(t, t.TempDir())
	for day := range Kept {
		r.Time = testTime.AddDate(0, 0, day)
		mustCopy(t, r)
	}
	r.Time = r.Time.Add(time.Hour)
	copies := mustCopy(t, r)
	if len(copies) != Kept || !copies[0].Time.Time.Equal(testTime) || !copies[Kept-1].Time.Time.Equal(r.Time) {
		t.Fatalf("copies = %v, want the last one of each day", copies)
	}
}

func TestManualCopiesAndDailyOnesAreKeptApart(t *testing.T) {
	r := testRunner(t, t.TempDir())
	r.Manual = true
	manual := make([]string, 0, Kept+1)
	for minute := range Kept + 1 {
		r.Time = testTime.Add(time.Duration(minute+1) * time.Minute)
		copies := mustCopy(t, r)
		if !copies[len(copies)-1].Manual {
			t.Fatalf("copies = %+v, want the last one to be manual", copies)
		}
		manual = append(manual, copies[len(copies)-1].ID)
	}
	r.Manual = false
	r.Time = testTime.Add(time.Hour)
	first := r.Run(t.Context())
	daily := first.Copies[len(first.Copies)-1]
	if got, want := idsOf(first.Copies), append(slices.Clone(manual[1:]), daily.ID); !slices.Equal(got, want) {
		t.Fatalf("copies = %v, want the last %d manual ones and the daily one %v", got, Kept, want)
	}
	if daily.Manual || !slices.Equal(first.Remove, manual[:1]) {
		t.Fatalf("result = %+v, want a daily copy and the oldest manual one removed", first)
	}
	for day := range Kept - 1 {
		r.Time = testTime.AddDate(0, 0, day+1)
		mustCopy(t, r)
	}
	r.Manual, r.Time = true, r.Time.Add(time.Hour)
	copies := mustCopy(t, r)
	if len(copies) != 2*Kept || !slices.Contains(idsOf(copies), daily.ID) || slices.Contains(idsOf(copies), manual[1]) {
		t.Fatalf("copies = %v, want every daily one and the last %d manual ones", idsOf(copies), Kept)
	}
}

func TestANewDiskLeavesTheBackupsOfTheOldOne(t *testing.T) {
	old := testRunner(t, t.TempDir())
	var ids []string
	for day := range 3 {
		old.Time = testTime.AddDate(0, 0, day)
		write(t, filepath.Join(old.Source, "rows"), strings.Repeat("x", day+1))
		ids = idsOf(mustCopy(t, old))
	}
	r := newRunner(t, old.Store)
	r.Since, r.Time = old.Time.Add(time.Hour), old.Time.Add(2*time.Hour)
	result := r.Run(t.Context())
	if got := idsOf(result.Copies); len(got) != len(ids)+1 || !slices.Equal(got[:len(ids)], ids) {
		t.Fatalf("backups = %v, want %v and the new one", got, ids)
	}
	if len(result.Remove) != 0 {
		t.Fatalf("the first backup of the new disk removes %v", result.Remove)
	}
}

// failOnce makes restic exit before it runs the command, as a container that is killed there.
func failOnce(t *testing.T, command string) {
	t.Helper()
	restic, err := exec.LookPath("restic")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	killed := filepath.Join(dir, "killed")
	script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = %s ] && [ ! -e %s ]; then touch %s; exit 137; fi\nexec %s \"$@\"\n",
		command, killed, killed, restic)
	if err = os.WriteFile(filepath.Join(dir, "restic"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestPruneDeletesOnlyTheCopiesItIsGiven(t *testing.T) {
	store := t.TempDir()
	r := newRunner(t, store)
	for hour := range 3 {
		write(t, filepath.Join(r.Source, "rows"), strings.Repeat(strconv.Itoa(hour), 4096))
		r.Time = testTime.Add(time.Duration(hour) * time.Hour)
		mustCopy(t, r)
	}
	stored := mustSnapshots(t, r)
	listed := stored[2].ID

	r.Remove, r.Keep = []string{""}, []string{listed}
	if err := r.Prune(t.Context()); err != nil || len(mustSnapshots(t, r)) != 3 {
		t.Fatalf("an empty list removed copies: %v, %v", mustSnapshots(t, r), err)
	}
	r.Remove = []string{stored[0].ID[:8], "removed earlier"}
	if err := r.Prune(t.Context()); err != nil || len(mustSnapshots(t, r)) != 3 {
		t.Fatalf("a cut-off ID removed copies: %v, %v", mustSnapshots(t, r), err)
	}
	r.Remove = []string{stored[0].ID, listed}
	if err := r.Prune(t.Context()); !errors.Is(err, errRemoveListed) || len(mustSnapshots(t, r)) != 3 {
		t.Fatalf("error = %v with %v left, want a refusal", err, mustSnapshots(t, r))
	}

	packs := countFiles(t, filepath.Join(store, testRepository, "data"))
	r.Remove = []string{stored[0].ID}
	failOnce(t, "prune")
	if err := r.Prune(t.Context()); err == nil {
		t.Fatal("the killed run reports success")
	}
	if left := mustSnapshots(t, r); len(left) != 2 || left[0].ID != stored[1].ID || left[1].ID != listed {
		t.Fatalf("the killed run left %v", left)
	}
	if err := r.Prune(t.Context()); err != nil {
		t.Fatal(err)
	}
	if left := countFiles(t, filepath.Join(store, testRepository, "data")); left >= packs {
		t.Fatalf("the store holds %d packs, want fewer than %d", left, packs)
	}
	if _, err := r.restic(t.Context(), "restore", listed+":"+r.Source, "--target", t.TempDir()); err != nil {
		t.Fatalf("the listed copy does not restore: %v", err)
	}
}

func countFiles(t *testing.T, dir string) int {
	t.Helper()
	count := 0
	if err := filepath.WalkDir(dir, func(_ string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			count++
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestACopyThatIsNotTaggedFails(t *testing.T) {
	restic, err := exec.LookPath("restic")
	if err != nil {
		t.Fatal(err)
	}
	r := newRunner(t, t.TempDir())
	mustCopy(t, r)
	dir := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = tag ] && exit 0\nexec " + restic + " \"$@\"\n"
	if err = os.WriteFile(filepath.Join(dir, "restic"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	r.Time = testTime.Add(time.Hour)
	if result := r.Run(t.Context()); result.Failure == "" {
		t.Fatalf("result = %+v, want a failure", result)
	}
}

func TestNoCopyWithoutAPassword(t *testing.T) {
	if _, err := Password("", testRepository); !errors.Is(err, errNoEncryptionKey) {
		t.Fatalf("error = %v, want %v", err, errNoEncryptionKey)
	}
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
		"refused keys":        {s3Error(t, "InvalidAccessKeyId", http.StatusForbidden, everything), FailureRefused},
		"full scratch folder": {s3Error(t, "no space left on device", http.StatusForbidden, writes), FailureOther},
		"full bucket":         {s3Error(t, "QuotaExceeded", http.StatusForbidden, writes), FailureFull},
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
	for range MaxRemoved {
		result.Remove = append(result.Remove, strings.Repeat("e", 64))
	}
	for range 2 * Kept {
		result.Copies = append(result.Copies, locov1alpha1.VolumeCopy{
			ID: strings.Repeat("f", 64), Time: metav1.Now(), SizeBytes: 1 << 50, Manual: true,
		})
	}
	message := encode(result)
	var decoded Result
	if err := json.Unmarshal(message, &decoded); err != nil || len(message) > messageLen {
		t.Fatalf("result takes %d bytes, %v", len(message), err)
	}
	if decoded.Failure != FailureUnreachable || len(decoded.Copies) != 2*Kept ||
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
