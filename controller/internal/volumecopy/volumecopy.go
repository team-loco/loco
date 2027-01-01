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
)

const (
	// Command is the controller's first argument that runs one copy.
	Command = "volume-copy"
	// Kept is how many copies of a volume stay in the store.
	Kept = 7

	EnvStore         = "LOCO_BACKUP_STORE"
	EnvRepository    = "LOCO_BACKUP_REPOSITORY"
	EnvEncryptionKey = "LOCO_BACKUP_ENCRYPTION_KEY"
	EnvTime          = "LOCO_BACKUP_TIME"
	EnvSource        = "LOCO_BACKUP_SOURCE"
	EnvScratch       = "LOCO_BACKUP_SCRATCH"

	// host is the same for every copy: restic looks for a copy's predecessor by host and path.
	host = "loco"
	// openTimeout ends the 15 minutes restic spends on a store that does not answer.
	openTimeout = time.Minute
	// stopTimeout is how long an interrupted restic may take to remove its lock from the repository.
	stopTimeout = 20 * time.Second
	passwordLen = 32
	// detailLen keeps the whole answer inside the 4096 bytes of a termination message.
	detailLen  = 1024
	resultMode = 0o600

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

// Copy is one copy of the volume in the store.
type Copy struct {
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	SizeBytes int64     `json:"sizeBytes"`
}

// Result is what one run answers.
type Result struct {
	// Copies are every copy in the store, oldest first.
	Copies  []Copy  `json:"copies,omitempty"`
	Failure Failure `json:"failure,omitempty"`
	// Detail is restic's own words, for the region's operator.
	Detail string `json:"detail,omitempty"`
}

// Runner copies one volume.
type Runner struct {
	// Store is the restic location that holds every repository, such as s3:https://host/bucket.
	Store string
	// Repository is the volume's own place in the store.
	Repository string
	// EncryptionKey is the installation's secret, which every repository's password comes from.
	EncryptionKey string
	// Time is when the copied disk was frozen.
	Time time.Time
	// Source is the folder the volume's disk is mounted at.
	Source string
	// Scratch is a writable folder for restic's temporary files.
	Scratch string

	password string
}

// commandError is a restic command that failed.
type commandError struct {
	code   int
	stderr string
	err    error
}

func (e *commandError) Error() string { return fmt.Sprintf("%v: %s", e.err, e.stderr) }

func (e *commandError) Unwrap() error { return e.err }

var errNoEncryptionKey = errors.New(EnvEncryptionKey + " is empty")

// Main runs the copy its environment describes, writes the answer where the kubelet reads the container's
// termination message, and returns the exit code.
func Main(ctx context.Context, terminationLog string) int {
	frozen, err := time.Parse(time.RFC3339, os.Getenv(EnvTime))
	if err != nil {
		panic(fmt.Errorf("%s: %w", EnvTime, err))
	}
	runner := &Runner{
		Store: os.Getenv(EnvStore), Repository: os.Getenv(EnvRepository), EncryptionKey: os.Getenv(EnvEncryptionKey),
		Time: frozen, Source: os.Getenv(EnvSource), Scratch: os.Getenv(EnvScratch),
	}
	result := runner.Run(ctx)
	message, err := json.Marshal(result)
	if err != nil {
		panic(fmt.Errorf("encode the copy's result: %w", err))
	}
	if err = os.WriteFile(terminationLog, message, resultMode); err != nil {
		slog.ErrorContext(ctx, "the copy's result is lost", "error", err)
		return 1
	}
	if result.Failure != "" {
		return 1
	}
	return 0
}

// Run makes one copy and removes the ones past Kept.
func (r *Runner) Run(ctx context.Context) Result {
	copies, err := r.run(ctx)
	if err == nil {
		return Result{Copies: copies}
	}
	slog.ErrorContext(ctx, "the copy failed", "error", err)
	detail := err.Error()
	return Result{Failure: failureOf(err), Detail: strings.ToValidUTF8(detail[max(0, len(detail)-detailLen):], "")}
}

func (r *Runner) run(ctx context.Context) ([]Copy, error) {
	if r.EncryptionKey == "" {
		return nil, errNoEncryptionKey
	}
	password, err := hkdf.Key(sha256.New, []byte(r.EncryptionKey), nil, r.Repository, passwordLen)
	if err != nil {
		return nil, fmt.Errorf("derive the repository's password: %w", err)
	}
	r.password = hex.EncodeToString(password)

	if err = r.open(ctx); err != nil {
		return nil, err
	}
	// A run that was killed leaves a lock, which restic counts as stale after 30 minutes.
	if _, err = r.restic(ctx, "unlock"); err != nil {
		return nil, err
	}
	if err = r.backup(ctx); err != nil {
		return nil, err
	}
	_, err = r.restic(ctx, "forget", "--group-by", "", "--keep-last", strconv.Itoa(Kept), "--prune")
	if exitCode(err) == exitLocked {
		slog.WarnContext(ctx, "old copies stay until the next run", "error", err)
		err = nil
	}
	if err != nil {
		return nil, err
	}
	return r.copies(ctx)
}

// open makes sure the volume's repository exists.
func (r *Runner) open(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	_, err := r.restic(ctx, "cat", "config")
	if exitCode(err) == exitNoRepository {
		_, err = r.restic(ctx, "init")
	}
	return err
}

func (r *Runner) backup(ctx context.Context) error {
	out, err := r.restic(ctx, "backup", "--json", "--quiet", "--no-scan", "--host", host,
		"--time", r.Time.UTC().Format(time.DateTime), "--exclude", r.Source+"/lost+found", r.Source)
	if exitCode(err) != exitIncomplete {
		return err
	}
	// restic keeps a copy that misses files; it must not count as one of the volume's copies.
	var summary struct {
		SnapshotID string `json:"snapshot_id"`
	}
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	if decodeErr := json.Unmarshal(lines[len(lines)-1], &summary); decodeErr != nil || summary.SnapshotID == "" {
		return errors.Join(err, fmt.Errorf("read which copy is incomplete: %w", decodeErr))
	}
	_, forgetErr := r.restic(ctx, "forget", summary.SnapshotID)
	return errors.Join(err, forgetErr)
}

func (r *Runner) copies(ctx context.Context) ([]Copy, error) {
	out, err := r.restic(ctx, "snapshots", "--json")
	if err != nil {
		return nil, err
	}
	var snapshots []struct {
		ID      string    `json:"id"`
		Time    time.Time `json:"time"`
		Summary struct {
			Size int64 `json:"total_bytes_processed"`
		} `json:"summary"`
	}
	if err = json.Unmarshal(out, &snapshots); err != nil {
		return nil, fmt.Errorf("read the list of copies: %w", err)
	}
	copies := make([]Copy, 0, len(snapshots))
	for _, snapshot := range snapshots {
		copies = append(copies, Copy{
			ID: snapshot.ID, Time: snapshot.Time.UTC().Truncate(time.Second), SizeBytes: snapshot.Summary.Size,
		})
	}
	slices.SortFunc(copies, func(a, b Copy) int {
		return cmp.Or(a.Time.Compare(b.Time), cmp.Compare(a.ID, b.ID))
	})
	return copies[max(0, len(copies)-Kept):], nil
}

// restic runs one command on the volume's repository and returns what it printed.
func (r *Runner) restic(ctx context.Context, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "restic", args...)
	command.Env = append(os.Environ(),
		"RESTIC_REPOSITORY="+r.Store+"/"+r.Repository,
		"RESTIC_PASSWORD="+r.password,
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
