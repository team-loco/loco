// Package volumecopy copies a volume's files to the region's backup storage with restic. It runs in the Job the
// controller starts for a copy and answers through the container's termination message.
package volumecopy

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	// Command is the controller's first argument that runs one copy.
	Command = "volume-copy"
	// Kept is how many days of copies a volume keeps in the store, one copy for each.
	Kept = 7

	EnvStore      = "LOCO_BACKUP_STORE"
	EnvRepository = "LOCO_BACKUP_REPOSITORY"
	EnvPassword   = "LOCO_BACKUP_PASSWORD"
	EnvTime       = "LOCO_BACKUP_TIME"
	EnvSource     = "LOCO_BACKUP_SOURCE"
	EnvScratch    = "LOCO_BACKUP_SCRATCH"

	// host is the same for every copy: restic looks for a copy's predecessor by host and path.
	host        = "loco"
	openTimeout = time.Minute
	// stopTimeout is how long an interrupted restic may take to remove its lock from the repository.
	stopTimeout = 20 * time.Second
	passwordLen = 32
	// messageLen is the most the kubelet keeps of a termination message.
	messageLen = 4096
	resultMode = 0o600
	// jsonEscapeLen is the length of an escaped character, such as \u003c.
	jsonEscapeLen = 6
	// completeTag marks the copies that hold every file.
	completeTag = "complete"

	exitIncomplete    = 3
	exitNoRepository  = 10
	exitLocked        = 11
	exitWrongPassword = 12
)

// Failure is why a copy failed.
type Failure string

const (
	FailureUnreachable Failure = "unreachable"
	FailureRefused     Failure = "refused"
	FailureFull        Failure = "full"
	FailureUnreadable  Failure = "unreadable"
	FailureWrongKey    Failure = "wrong_key"
	FailureLocked      Failure = "locked"
	FailureOther       Failure = "other"
)

// Result is what one run answers.
type Result struct {
	// Copies are the newest complete copies in the store, oldest first. Without a Failure the last is this run's.
	Copies  []locov1alpha1.VolumeCopy `json:"copies,omitempty"`
	Failure Failure                   `json:"failure,omitempty"`
	// Detail is restic's own words on the Failure, or on old copies that could not be removed, for the operator.
	Detail string `json:"detail,omitempty"`
}

// Runner copies one volume.
type Runner struct {
	// Store is the restic location that holds every repository, such as s3:https://host/bucket.
	Store string
	// Repository is the volume's own place in the store.
	Repository string
	// Password opens the volume's repository and no other.
	Password string
	// Time is when the copied disk was frozen.
	Time time.Time
	// Source is the folder the volume's disk is mounted at.
	Source string
	// Scratch is a writable folder for restic's temporary files.
	Scratch string
	// OpenTimeout ends the 15 minutes restic spends on a store that does not answer.
	OpenTimeout time.Duration
}

// commandError is a restic command that failed.
type commandError struct {
	code   int
	stderr string
	err    error
}

func (e *commandError) Error() string { return fmt.Sprintf("%v: %s", e.err, e.stderr) }

func (e *commandError) Unwrap() error { return e.err }

var errNoPassword = errors.New(EnvPassword + " is empty")

// Password is the password of one repository, which the installation's encryption key gives and nobody can turn
// back into the key.
func Password(encryptionKey, repository string) (string, error) {
	password, err := hkdf.Key(sha256.New, []byte(encryptionKey), nil, repository, passwordLen)
	if err != nil {
		return "", fmt.Errorf("derive a repository's password: %w", err)
	}
	return hex.EncodeToString(password), nil
}

// Main runs the copy its environment describes, writes the answer where the kubelet reads the container's
// termination message, and returns the exit code.
func Main(ctx context.Context, terminationLog string) int {
	frozen, err := time.Parse(time.RFC3339, os.Getenv(EnvTime))
	if err != nil {
		panic(fmt.Errorf("%s: %w", EnvTime, err))
	}
	runner := &Runner{
		Store: os.Getenv(EnvStore), Repository: os.Getenv(EnvRepository), Password: os.Getenv(EnvPassword),
		OpenTimeout: openTimeout, Time: frozen, Source: os.Getenv(EnvSource), Scratch: os.Getenv(EnvScratch),
	}
	result := runner.Run(ctx)
	if err = os.WriteFile(terminationLog, encode(result), resultMode); err != nil {
		slog.ErrorContext(ctx, "the copy's result is lost", "error", err)
		return 1
	}
	if result.Failure != "" {
		return 1
	}
	return 0
}

// encode fits the result into a termination message. Only the detail gives way, from its start: restic's last
// words name the cause.
func encode(result Result) []byte {
	for {
		message, err := json.Marshal(result)
		if err != nil {
			panic(fmt.Errorf("encode the copy's result: %w", err))
		}
		if len(message) <= messageLen {
			return message
		}
		// JSON writes one byte as six at most.
		excess := (len(message) - messageLen + jsonEscapeLen - 1) / jsonEscapeLen
		result.Detail = strings.ToValidUTF8(result.Detail[min(len(result.Detail), excess):], "")
	}
}

// Run makes one copy and removes the ones past Kept.
func (r *Runner) Run(ctx context.Context) Result {
	retentionErr, err := r.copy(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "the copy failed", "error", err)
		return Result{Failure: failureOf(err), Detail: err.Error()}
	}
	copies, err := r.copies(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "the copies could not be listed", "error", err)
		return Result{Failure: failureOf(err), Detail: err.Error()}
	}
	result := Result{Copies: copies}
	if retentionErr != nil {
		slog.ErrorContext(ctx, "old copies stay until the next run", "error", retentionErr)
		result.Detail = retentionErr.Error()
	}
	return result
}

// copy adds a complete copy to the store. It has one even when removing the old ones fails.
func (r *Runner) copy(ctx context.Context) (retentionErr, err error) {
	if r.Password == "" {
		return nil, errNoPassword
	}
	if err = r.open(ctx); err != nil {
		return nil, err
	}
	// Every complete copy has its tag from here on, so the one without it after the backup is the new one.
	if err = r.removeIncomplete(ctx); err != nil {
		return nil, err
	}
	// restic exits 3 and keeps the copy when it misses a file; that one stays without the tag.
	_, err = r.restic(ctx, "backup", "--quiet", "--no-scan", "--host", host,
		"--time", r.Time.UTC().Format(time.DateTime), "--exclude", r.Source+"/lost+found", r.Source)
	if err != nil {
		return nil, err
	}
	if _, err = r.restic(ctx, "tag", "--add", completeTag); err != nil {
		return nil, err
	}
	_, retentionErr = r.restic(ctx, "forget", "--tag", completeTag, "--group-by", "",
		"--keep-daily", strconv.Itoa(Kept), "--prune")
	return retentionErr, nil
}

// open makes sure the volume's repository exists, and removes the locks of runs that were killed, which restic
// counts as stale after 30 minutes.
func (r *Runner) open(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, r.OpenTimeout)
	defer cancel()
	_, err := r.restic(ctx, "unlock")
	if exitCode(err) == exitNoRepository {
		_, err = r.restic(ctx, "init")
	}
	return err
}

// snapshot is a copy as restic lists it.
type snapshot struct {
	ID      string    `json:"id"`
	Time    time.Time `json:"time"`
	Tags    []string  `json:"tags"`
	Summary struct {
		Size int64 `json:"total_bytes_processed"`
	} `json:"summary"`
}

func (r *Runner) snapshots(ctx context.Context, filter ...string) ([]snapshot, error) {
	out, err := r.restic(ctx, append([]string{"snapshots", "--json"}, filter...)...)
	if err != nil {
		return nil, err
	}
	var snapshots []snapshot
	if err = json.Unmarshal(out, &snapshots); err != nil {
		return nil, fmt.Errorf("read the list of copies: %w", err)
	}
	return snapshots, nil
}

func (r *Runner) removeIncomplete(ctx context.Context) error {
	snapshots, err := r.snapshots(ctx)
	if err != nil {
		return err
	}
	forget := []string{"forget"}
	for _, stored := range snapshots {
		if !slices.Contains(stored.Tags, completeTag) {
			forget = append(forget, stored.ID)
		}
	}
	if len(forget) == 1 {
		return nil
	}
	_, err = r.restic(ctx, forget...)
	return err
}

func (r *Runner) copies(ctx context.Context) ([]locov1alpha1.VolumeCopy, error) {
	snapshots, err := r.snapshots(ctx, "--tag", completeTag)
	if err != nil {
		return nil, err
	}
	copies := make([]locov1alpha1.VolumeCopy, 0, len(snapshots))
	for _, stored := range snapshots {
		copies = append(copies, locov1alpha1.VolumeCopy{
			ID: stored.ID, Time: metav1.NewTime(stored.Time), SizeBytes: stored.Summary.Size,
		})
	}
	slices.SortFunc(copies, func(a, b locov1alpha1.VolumeCopy) int {
		return cmp.Or(a.Time.Compare(b.Time.Time), cmp.Compare(a.ID, b.ID))
	})
	return copies[max(0, len(copies)-Kept):], nil
}

// restic runs one command on the volume's repository and returns what it printed.
func (r *Runner) restic(ctx context.Context, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "restic", args...)
	command.Env = append(os.Environ(),
		"RESTIC_REPOSITORY="+r.Store+"/"+r.Repository,
		"RESTIC_PASSWORD="+r.Password,
		"RESTIC_CACHE_DIR="+r.Scratch,
		"TMPDIR="+r.Scratch,
		"TZ=UTC",
	)
	command.Cancel = func() error { return command.Process.Signal(syscall.SIGTERM) }
	command.WaitDelay = stopTimeout
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}
	failed := &commandError{
		code: command.ProcessState.ExitCode(), stderr: strings.TrimSpace(stderr.String()),
		err: fmt.Errorf("restic %s: %w", args[0], cmp.Or(ctx.Err(), err)),
	}
	return stdout.Bytes(), failed
}

func exitCode(err error) int {
	if failed, ok := errors.AsType[*commandError](err); ok {
		return failed.code
	}
	return 0
}

// phrases are what restic and S3 stores say about each failure, the more specific first.
var phrases = []struct {
	failure Failure
	words   []string
}{
	{FailureFull, []string{"QuotaExceeded", "quota exceeded", "InsufficientStorage", "StorageFull", "no space left"}},
	{FailureRefused, []string{
		"Access Denied", "AccessDenied", "InvalidAccessKeyId", "SignatureDoesNotMatch", "NoSuchBucket",
		"bucket does not exist",
	}},
	{FailureUnreachable, []string{
		"dial tcp", "no such host", "connection refused", "connection reset", "i/o timeout", "TLS handshake",
		"x509:", "unexpected EOF", "ServiceUnavailable", "SlowDown",
	}},
}

func failureOf(err error) Failure {
	// Only opening the repository has a deadline.
	if errors.Is(err, context.DeadlineExceeded) {
		return FailureUnreachable
	}
	switch exitCode(err) {
	case exitIncomplete:
		return FailureUnreadable
	case exitLocked:
		return FailureLocked
	case exitWrongPassword:
		return FailureWrongKey
	}
	message := strings.ToLower(err.Error())
	for _, known := range phrases {
		if slices.ContainsFunc(known.words, func(word string) bool {
			return strings.Contains(message, strings.ToLower(word))
		}) {
			return known.failure
		}
	}
	return FailureOther
}
