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
	"strings"
	"syscall"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	locov1alpha1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

const (
	// Command is the controller's first argument that works on a volume's repository; the second is a Task.
	Command = "volume-copy"
	// Kept is how many days of copies a volume keeps in the store, one copy for each, and how many copies that
	// someone asked for.
	Kept = 7
	// MaxRemoved is how many copies one run names for removal, so that they fit its answer.
	MaxRemoved = 20

	EnvStore      = "LOCO_BACKUP_STORE"
	EnvRepository = "LOCO_BACKUP_REPOSITORY"
	EnvPassword   = "LOCO_BACKUP_PASSWORD"
	// EnvRemove and EnvKeep are the IDs of the copies TaskPrune deletes and of the ones the volume lists, separated by
	// commas.
	EnvRemove = "LOCO_BACKUP_REMOVE"
	EnvKeep   = "LOCO_BACKUP_KEEP"
	// EnvCopy is the ID of the copy TaskRestore writes.
	EnvCopy = "LOCO_BACKUP_COPY"
	EnvTime = "LOCO_BACKUP_TIME"
	// EnvManual is set for a copy that someone asked for.
	EnvManual = "LOCO_BACKUP_MANUAL"
	// EnvSince is when the volume's disk was new.
	EnvSince   = "LOCO_BACKUP_SINCE"
	EnvSource  = "LOCO_BACKUP_SOURCE"
	EnvScratch = "LOCO_BACKUP_SCRATCH"

	// host is the same for every copy: restic looks for a copy's predecessor by host and path.
	host        = "loco"
	openTimeout = time.Minute
	// stopTimeout is how long an interrupted restic may take to remove its lock from the repository.
	stopTimeout = 20 * time.Second
	passwordLen = 32
	// lockWait is how long a restore waits for the removal of old copies, which has the repository to itself.
	lockWait = "30m"
	// readerWait is how long a copy waits for a restore of the same volume's older copy. The time limit of its Job
	// ends it earlier.
	readerWait = "12h"
	// messageLen is the most the kubelet keeps of a termination message.
	messageLen = 4096
	resultMode = 0o600
	// jsonEscapeLen is the length of an escaped character, such as \u003c.
	jsonEscapeLen = 6
	// completeTag marks the copies that hold every file.
	completeTag = "complete"
	// manualTag marks the copies that someone asked for.
	manualTag = "manual"

	exitIncomplete    = 3
	exitNoRepository  = 10
	exitLocked        = 11
	exitWrongPassword = 12
)

// Task is what one run does to a volume's repository.
type Task string

const (
	// TaskCopy adds a copy of the disk and deletes none.
	TaskCopy Task = "copy"
	// TaskPrune deletes the copies it is given.
	TaskPrune Task = "prune"
	// TaskRestore writes one copy's files to the disk.
	TaskRestore Task = "restore"
	// TaskPurge deletes every copy.
	TaskPurge Task = "purge"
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
	// FailureMissing is a copy that is not in the store.
	FailureMissing Failure = "missing"
	// FailureDiskFull is a disk that has no room for the copy's files.
	FailureDiskFull Failure = "disk-full"
	FailureOther    Failure = "other"
)

// Result is what one run answers.
type Result struct {
	// Copies are the last complete daily copy of each of the newest Kept days and the newest Kept complete manual
	// ones, oldest first. Without a Failure the last is this run's.
	Copies []locov1alpha1.VolumeCopy `json:"copies,omitempty"`
	// Remove is the IDs of the oldest other copies in the store, and of the incomplete ones.
	Remove  []string `json:"remove,omitempty"`
	Failure Failure  `json:"failure,omitempty"`
	// Detail is restic's own words on the Failure, for the operator.
	Detail string `json:"detail,omitempty"`
}

// Runner works on one volume's repository.
type Runner struct {
	// Store is the restic location that holds every repository, such as s3:https://host/bucket.
	Store string
	// Repository is the volume's own place in the store.
	Repository string
	// Password opens the volume's repository and no other.
	Password string
	// Time is when the copied disk was frozen.
	Time time.Time
	// Since is when the volume's disk was new. Older copies are of a disk that is gone.
	Since time.Time
	// Manual is whether someone asked for the copy.
	Manual bool
	// Remove and Keep are the IDs of the copies that Prune deletes and of the ones it must not.
	Remove, Keep []string
	// Copy is the ID of the copy that Restore writes.
	Copy string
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

var (
	errNoPassword      = errors.New(EnvPassword + " is empty")
	errNoEncryptionKey = errors.New("the encryption key is empty")
	errRemoveListed    = errors.New("refused to remove a copy that the volume lists")
	errNotListed       = errors.New("the store does not list the new copy as complete")
	errDiskFull        = errors.New("the files do not fit on the disk")
	errTask            = errors.New("unknown task")
)

// Password is the password of one repository, which the installation's encryption key gives and nobody can turn
// back into the key.
func Password(encryptionKey, repository string) (string, error) {
	if encryptionKey == "" {
		return "", errNoEncryptionKey
	}
	password, err := hkdf.Key(sha256.New, []byte(encryptionKey), nil, repository, passwordLen)
	if err != nil {
		return "", fmt.Errorf("derive a repository's password: %w", err)
	}
	return hex.EncodeToString(password), nil
}

// Main runs the task on what its environment describes, writes the answer where the kubelet reads the container's
// termination message, and returns the exit code.
func Main(ctx context.Context, task Task, terminationLog string) int {
	runner := &Runner{
		Store: os.Getenv(EnvStore), Repository: os.Getenv(EnvRepository), Password: os.Getenv(EnvPassword),
		OpenTimeout: openTimeout, Source: os.Getenv(EnvSource), Scratch: os.Getenv(EnvScratch),
	}
	var result Result
	switch task {
	case TaskCopy:
		runner.Time, runner.Since = mustTime(EnvTime), mustTime(EnvSince)
		runner.Manual = os.Getenv(EnvManual) != ""
		result = runner.Run(ctx)
	case TaskPrune:
		runner.Remove = strings.Split(os.Getenv(EnvRemove), ",")
		runner.Keep = strings.Split(os.Getenv(EnvKeep), ",")
		result = resultOf(ctx, runner.Prune(ctx))
	case TaskRestore:
		runner.Copy = os.Getenv(EnvCopy)
		result = resultOf(ctx, runner.Restore(ctx))
	case TaskPurge:
		result = resultOf(ctx, runner.Purge(ctx))
	default:
		panic(fmt.Errorf("%w %q", errTask, task))
	}
	if err := os.WriteFile(terminationLog, encode(result), resultMode); err != nil {
		slog.ErrorContext(ctx, "the copy's result is lost", "error", err)
		return 1
	}
	if result.Failure != "" {
		return 1
	}
	return 0
}

func mustTime(variable string) time.Time {
	value, err := time.Parse(time.RFC3339, os.Getenv(variable))
	if err != nil {
		panic(fmt.Errorf("%s: %w", variable, err))
	}
	return value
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

// Run makes one copy and deletes none.
func (r *Runner) Run(ctx context.Context) Result {
	stored, err := r.copy(ctx)
	if err != nil {
		return resultOf(ctx, err)
	}
	result := Result{Copies: kept(stored, r.Since)}
	for _, old := range stored {
		listed := slices.ContainsFunc(result.Copies, func(c locov1alpha1.VolumeCopy) bool { return c.ID == old.ID })
		if !listed && len(result.Remove) < MaxRemoved {
			result.Remove = append(result.Remove, old.ID)
		}
	}
	return result
}

func resultOf(ctx context.Context, err error) Result {
	if err == nil {
		return Result{}
	}
	slog.ErrorContext(ctx, "the task failed", "error", err)
	return Result{Failure: failureOf(err), Detail: err.Error()}
}

// copy adds a complete copy to the store and returns everything the store holds, oldest first.
func (r *Runner) copy(ctx context.Context) ([]snapshot, error) {
	if r.Password == "" {
		return nil, errNoPassword
	}
	if err := r.open(ctx); err != nil {
		return nil, err
	}
	// restic exits 3 and keeps the copy when it misses a file; that one stays without the tag.
	args := []string{"backup", "--quiet", "--json", "--no-scan", "--host", host,
		"--time", r.Time.UTC().Format(time.DateTime), "--exclude", r.Source + "/lost+found"}
	if r.Manual {
		args = append(args, "--tag", manualTag)
	}
	out, err := r.restic(ctx, append(args, r.Source)...)
	if err != nil {
		return nil, err
	}
	var made struct {
		ID string `json:"snapshot_id"`
	}
	if err = json.Unmarshal(out, &made); err != nil {
		return nil, fmt.Errorf("read the new copy's ID: %w", err)
	}
	// The tag gives the copy another ID.
	if _, err = r.restic(ctx, "tag", "--add", completeTag, made.ID, "--retry-lock", readerWait); err != nil {
		return nil, err
	}
	stored, err := r.snapshots(ctx)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(stored, func(s snapshot) bool { return s.complete() && s.Time.Equal(r.Time) }) {
		return nil, errNotListed
	}
	return stored, nil
}

// kept is the copies a volume lists. Both lists are oldest first.
func kept(stored []snapshot, since time.Time) []locov1alpha1.VolumeCopy {
	var daily, manual []snapshot
	for _, next := range stored {
		switch {
		case !next.complete():
		case next.manual():
			manual = append(manual, next)
		default:
			daily = append(daily, next)
		}
	}
	copies := lastOfEachDay(daily, since)
	for _, next := range manual[max(0, len(manual)-Kept):] {
		copies = append(copies, volumeCopy(next))
	}
	slices.SortStableFunc(copies, func(a, b locov1alpha1.VolumeCopy) int { return a.Time.Compare(b.Time.Time) })
	return copies
}

func volumeCopy(stored snapshot) locov1alpha1.VolumeCopy {
	return locov1alpha1.VolumeCopy{
		ID: stored.ID, Time: metav1.NewTime(stored.Time), SizeBytes: stored.Summary.Size, Manual: stored.manual(),
	}
}

// lastOfEachDay is the last copy of each of the newest Kept days. A day on which the volume got a new disk has
// two: the last one of the old disk and the last one of the new. Both lists are oldest first.
func lastOfEachDay(stored []snapshot, since time.Time) []locov1alpha1.VolumeCopy {
	type slot struct {
		date    string
		oldDisk bool
	}
	var copies []locov1alpha1.VolumeCopy
	var last slot
	for _, next := range stored {
		in := slot{date: next.Time.UTC().Format(time.DateOnly), oldDisk: next.Time.Before(since)}
		if in == last {
			copies = copies[:len(copies)-1]
		}
		last = in
		copies = append(copies, volumeCopy(next))
	}
	return copies[max(0, len(copies)-Kept):]
}

// Prune deletes the copies in Remove, and then the files that no copy has. A run that was killed between the two can
// be repeated.
func (r *Runner) Prune(ctx context.Context) error {
	if r.Password == "" {
		return errNoPassword
	}
	if slices.ContainsFunc(r.Remove, func(id string) bool { return slices.Contains(r.Keep, id) }) {
		return errRemoveListed
	}
	if err := r.unlock(ctx); err != nil {
		return err
	}
	stored, err := r.snapshots(ctx)
	if err != nil {
		return err
	}
	forget := []string{"forget"}
	for _, old := range stored {
		if slices.Contains(r.Remove, old.ID) {
			forget = append(forget, old.ID)
		}
	}
	if len(forget) > 1 {
		if _, err = r.restic(ctx, forget...); err != nil {
			return err
		}
	}
	_, err = r.restic(ctx, "prune")
	return err
}

// Restore writes the copy's files to the disk, with the owner and mode of each one and of the disk's root.
func (r *Runner) Restore(ctx context.Context) error {
	if r.Password == "" {
		return errNoPassword
	}
	if err := r.unlock(ctx); err != nil {
		return err
	}
	// A copy has the path its disk was mounted at. Only the whole path restores the root's own owner and mode, which
	// the kubelet compares before it changes those of every file.
	// Sparse files take the space they took on the copied disk.
	_, err := r.restic(ctx, "restore", r.Copy, "--target", "/", "--include", r.Source, "--sparse", "--quiet",
		"--retry-lock", lockWait)
	if err != nil && strings.Contains(err.Error(), "no space left on device") {
		return fmt.Errorf("%w: %w", errDiskFull, err)
	}
	return err
}

// Purge deletes every copy. A few small files of the empty repository stay.
func (r *Runner) Purge(ctx context.Context) error {
	if r.Password == "" {
		return errNoPassword
	}
	err := r.unlock(ctx)
	if exitCode(err) == exitNoRepository {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = r.restic(ctx, "forget", "--host", host, "--unsafe-allow-remove-all"); err != nil {
		return err
	}
	// forget can prune by itself, but only what the same run forgot.
	_, err = r.restic(ctx, "prune")
	return err
}

// open makes sure the volume's repository exists and has no leftover locks.
func (r *Runner) open(ctx context.Context) error {
	err := r.unlock(ctx)
	if exitCode(err) != exitNoRepository {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, r.OpenTimeout)
	defer cancel()
	_, err = r.restic(ctx, "init")
	return err
}

// unlock opens the repository and removes the locks of runs that were killed, which restic counts as stale after
// 30 minutes.
func (r *Runner) unlock(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, r.OpenTimeout)
	defer cancel()
	_, err := r.restic(ctx, "unlock")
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

// complete is whether the copy holds every file.
func (s snapshot) complete() bool { return slices.Contains(s.Tags, completeTag) }

// manual is whether someone asked for the copy.
func (s snapshot) manual() bool { return slices.Contains(s.Tags, manualTag) }

// snapshots lists everything in the store, oldest first.
func (r *Runner) snapshots(ctx context.Context) ([]snapshot, error) {
	out, err := r.restic(ctx, "snapshots", "--json")
	if err != nil {
		return nil, err
	}
	var snapshots []snapshot
	if err = json.Unmarshal(out, &snapshots); err != nil {
		return nil, fmt.Errorf("read the list of copies: %w", err)
	}
	slices.SortFunc(snapshots, func(a, b snapshot) int {
		return cmp.Or(a.Time.Compare(b.Time), cmp.Compare(a.ID, b.ID))
	})
	return snapshots, nil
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
	{FailureMissing, []string{"failed to find snapshot"}},
	{FailureFull, []string{"QuotaExceeded", "quota exceeded", "InsufficientStorage", "StorageFull"}},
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
	if errors.Is(err, errDiskFull) {
		return FailureDiskFull
	}
	switch exitCode(err) {
	case exitIncomplete:
		return FailureUnreadable
	case exitNoRepository:
		return FailureMissing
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
