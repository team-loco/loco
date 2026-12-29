// Package varref parses and resolves the references in a resource's variables: ${{ secrets.NAME }}
// names a secret of the environment, ${{ resource.KEY }} an output of another resource in it.
package varref

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"connectrpc.com/connect/v2"

	"github.com/team-loco/loco/internal/rpcerr"
)

// Secrets is the source a reference to a secret of the environment names.
const Secrets = "secrets"

// Built-in outputs every resource provides.
const (
	PrivateHost = "PRIVATE_HOST"
	Port        = "PORT"
	PrivateURL  = "PRIVATE_URL"
	PublicURL   = "PUBLIC_URL"
)

// Built-in outputs every bucket provides.
const (
	S3Endpoint        = "S3_ENDPOINT"
	S3Region          = "S3_REGION"
	S3Bucket          = "S3_BUCKET"
	S3ForcePathStyle  = "S3_FORCE_PATH_STYLE"
	S3AccessKeyID     = "S3_ACCESS_KEY_ID"
	S3SecretAccessKey = "S3_SECRET_ACCESS_KEY"
)

var (
	ErrMalformed = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"reference is not of the form ${{ secrets.NAME }} or ${{ resource.NAME }}",
	)
	ErrUnknownSecret = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"reference names a secret the environment does not have",
	)
	ErrUnknownResource = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"reference names a resource the workspace does not have",
	)
	ErrUnknownOutput = rpcerr.NewCoded(
		connect.CodeFailedPrecondition,
		"reference names a variable the resource does not provide",
	)
	ErrCycle         = rpcerr.NewCoded(connect.CodeInvalidArgument, "references form a cycle")
	ErrValueTooLarge = rpcerr.NewCoded(connect.CodeInvalidArgument, "variable exceeds the size limit")
	// ErrTotalTooLarge is the one error of Resolve that belongs to the resource, not to a variable.
	ErrTotalTooLarge = rpcerr.NewCoded(
		connect.CodeInvalidArgument,
		"the resource's variables and those they refer to total over 256 KiB",
	)
)

const (
	// MaxValueBytes caps one variable's value, before and after its references resolve; a secret's default cap equals it.
	MaxValueBytes = 64 * 1024
	// MaxTotalBytes caps a resource's variables plus those they refer to; with 768 KiB of secrets they reach 1 MiB.
	MaxTotalBytes = 256 * 1024
	// maxCycleSteps is how many variables of a cycle ErrCycle names.
	maxCycleSteps = 10
	// maxDetailText is the longest name, reference or value an error quotes whole: a slug of 63
	// bytes, a dot and a name of 64.
	maxDetailText = 128
)

var (
	refPattern = regexp.MustCompile(`\$\{\{(.*?)\}\}`)
	refInner   = regexp.MustCompile(`^\s*([a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?)\.([A-Za-z_][A-Za-z0-9_]*)\s*$`)
)

// Ref is one reference in a value.
type Ref struct {
	Source string
	Key    string
}

// IsSecret reports whether the reference names a secret.
func (r Ref) IsSecret() bool {
	return r.Source == Secrets
}

// String is the reference in its canonical form.
func (r Ref) String() string {
	return "${{ " + r.Source + "." + r.Key + " }}"
}

// Parse returns the references in value in order.
func Parse(value string) ([]Ref, error) {
	var refs []Ref
	if _, err := Render(value, func(ref Ref) (string, error) {
		refs = append(refs, ref)
		return "", nil
	}); err != nil {
		return nil, err
	}
	return refs, nil
}

// Render replaces every reference in value with what lookup returns for it.
func Render(value string, lookup func(Ref) (string, error)) (string, error) {
	var b strings.Builder
	last := 0
	for _, loc := range refPattern.FindAllStringSubmatchIndex(value, -1) {
		parts := refInner.FindStringSubmatch(value[loc[2]:loc[3]])
		if parts == nil {
			return "", ErrMalformed.Detail("%s", quoted(value[loc[0]:loc[1]]))
		}
		replacement, err := lookup(Ref{Source: parts[1], Key: parts[2]})
		if err != nil {
			return "", err
		}
		b.WriteString(value[last:loc[0]])
		b.WriteString(replacement)
		last = loc[1]
	}
	b.WriteString(value[last:])
	return b.String(), nil
}

// Target is what a resource in the environment provides to references.
type Target struct {
	// Port is the port it listens on, 0 for none.
	Port int32
	// PublicHost is its domain, "" for none.
	PublicHost string
	// Env is its variables as written.
	Env map[string]string
	// Bucket is set for a bucket, which provides its S3 outputs in place of the others.
	Bucket *Bucket
}

// Bucket is what a bucket provides to references.
type Bucket struct {
	// Endpoint is the base URL of its region's S3 endpoint, which SDKs address it under by name, in the
	// path with ForcePathStyle.
	Endpoint       string
	ForcePathStyle bool
	Name           string
	Region         string
	AccessKeyID    string
	// SecretKeyName is the secret that holds its secret access key.
	SecretKeyName string
}

// Output is one built-in output of a resource. A secret output's value is a reference to the
// secret that holds it.
type Output struct {
	Key    string
	Value  string
	Secret bool
}

// Outputs lists the built-in outputs of the resource named name.
func Outputs(name string, t Target) []Output {
	if b := t.Bucket; b != nil {
		return []Output{
			{Key: S3Endpoint, Value: b.Endpoint},
			{Key: S3Region, Value: b.Region},
			{Key: S3Bucket, Value: b.Name},
			{Key: S3ForcePathStyle, Value: strconv.FormatBool(b.ForcePathStyle)},
			{Key: S3AccessKeyID, Value: b.AccessKeyID},
			{Key: S3SecretAccessKey, Value: Ref{Source: Secrets, Key: b.SecretKeyName}.String(), Secret: true},
		}
	}
	outputs := []Output{{Key: PrivateHost, Value: name}}
	if t.Port > 0 {
		port := strconv.Itoa(int(t.Port))
		outputs = append(outputs,
			Output{Key: Port, Value: port},
			Output{Key: PrivateURL, Value: "http://" + name + ":" + port},
		)
	}
	if t.PublicHost != "" {
		outputs = append(outputs, Output{Key: PublicURL, Value: "https://" + t.PublicHost})
	}
	return outputs
}

// Environment is what the references of one environment resolve against.
type Environment struct {
	// Secrets holds the names of the environment's secrets.
	Secrets map[string]bool
	// Resources holds the workspace's resources by name.
	Resources map[string]Target
}

// Resolved is a resource's variables with every reference to another resource replaced.
type Resolved struct {
	// Plain holds the variables that reference no secret, fully resolved.
	Plain map[string]string
	// Secret holds the variables that reference a secret, with only secret references left.
	Secret map[string]string
}

// Usage is one reference a variable makes to a resource's output.
type Usage struct {
	Variable string
	Ref      Ref
}

// ResourceUsages lists the references a set of variables makes to resources, by variable name and
// then position, each once per variable. A malformed value makes none.
func ResourceUsages(env map[string]string) []Usage {
	var usages []Usage
	for _, name := range slices.Sorted(maps.Keys(env)) {
		refs, err := Parse(env[name])
		if err != nil {
			continue
		}
		seen := map[Ref]bool{}
		for _, ref := range refs {
			if !ref.IsSecret() && !seen[ref] {
				seen[ref] = true
				usages = append(usages, Usage{Variable: name, Ref: ref})
			}
		}
	}
	return usages
}

// ReferencedResources lists the resources a set of variables refers to, sorted.
func ReferencedResources(env map[string]string) []string {
	seen := map[string]bool{}
	for _, usage := range ResourceUsages(env) {
		seen[usage.Ref.Source] = true
	}
	return slices.Sorted(maps.Keys(seen))
}

// SecretNames lists the secrets a set of secret-bearing variables reads, sorted.
func SecretNames(secretEnv map[string]string) []string {
	seen := map[string]bool{}
	for _, value := range secretEnv {
		refs, err := Parse(value)
		if err != nil {
			continue
		}
		for _, ref := range refs {
			if ref.IsSecret() {
				seen[ref.Key] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// SecretBytes is the size of the Secret that carries secretEnv: each variable's name and its value
// once every reference is replaced by the secret of that name, whose size sizes holds.
func SecretBytes(secretEnv map[string]string, sizes map[string]int64) int64 {
	var total int64
	for name, value := range secretEnv {
		total += int64(len(name) + len(value))
		for _, match := range refPattern.FindAllStringSubmatch(value, -1) {
			if parts := refInner.FindStringSubmatch(match[1]); parts != nil {
				total += sizes[parts[2]] - int64(len(match[0]))
			}
		}
	}
	return total
}

// VariableError is why one variable does not resolve.
type VariableError struct {
	Name string
	Err  error
}

func (e *VariableError) Error() string {
	return e.Err.Error()
}

func (e *VariableError) Unwrap() error {
	return e.Err
}

// Resolve resolves the variables env of the resource named self, which replace the variables
// the environment records for it. The error is ErrTotalTooLarge, or joins one *VariableError per
// failing variable, in name order.
func (e Environment) Resolve(self string, target Target, env map[string]string) (Resolved, error) {
	target.Env = env
	r := &resolver{env: e, self: self, target: target, read: map[node]outcome{}, open: map[node]bool{}}

	resolved := Resolved{Plain: map[string]string{}, Secret: map[string]string{}}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(env)) {
		value, err := r.variable(node{resource: self, key: name})
		if failed, ok := errors.AsType[*failure](err); ok {
			detailed := failed.kind.Detail("%s%s", quoted(name), failed.detail)
			errs = append(errs, &VariableError{Name: name, Err: detailed})
			continue
		}
		if err != nil {
			return Resolved{}, err
		}
		if hasSecret(value) {
			resolved.Secret[name] = value
		} else {
			resolved.Plain[name] = value
		}
	}
	if len(errs) > 0 {
		return Resolved{}, errors.Join(errs...)
	}
	return resolved, nil
}

// VariableErrors splits an error Resolve returned into its variables' errors.
func VariableErrors(err error) []*VariableError {
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		if variable, isVariable := errors.AsType[*VariableError](err); isVariable {
			return []*VariableError{variable}
		}
		return nil
	}
	var out []*VariableError
	for _, inner := range joined.Unwrap() {
		if variable, isVariable := errors.AsType[*VariableError](inner); isVariable {
			out = append(out, variable)
		}
	}
	return out
}

func hasSecret(value string) bool {
	refs, err := Parse(value)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(refs, Ref.IsSecret)
}

type node struct {
	resource string
	key      string
}

func (n node) String() string {
	return n.resource + "." + n.key
}

// failure is why a variable does not resolve. detail follows the name of the variable being resolved.
type failure struct {
	kind   *rpcerr.CodedError
	detail string
}

func (f *failure) Error() string {
	return f.kind.Error() + f.detail
}

func (f *failure) Unwrap() error {
	return f.kind
}

// outcome is what reading a variable gave.
type outcome struct {
	value string
	err   error
}

type resolver struct {
	env Environment
	// self and target are the deployed resource with the variables being resolved, in place of what env records.
	self   string
	target Target
	read   map[node]outcome
	path   []node
	// open holds the nodes in path.
	open map[node]bool
	// total is the bytes charged against MaxTotalBytes.
	total int
}

// variable resolves the variable n of a resource, leaving its secret references in place. It
// reads each variable once.
func (r *resolver) variable(n node) (string, error) {
	if done, ok := r.read[n]; ok {
		return done.value, done.err
	}
	if r.open[n] {
		return "", r.cycle(n)
	}
	r.path = append(r.path, n)
	r.open[n] = true
	value, err := r.expand(n)
	delete(r.open, n)
	r.path = r.path[:len(r.path)-1]
	r.read[n] = outcome{value: value, err: err}
	return value, err
}

// cycle is the error of a reference to n while n is being read.
func (r *resolver) cycle(n node) error {
	steps := r.path[slices.Index(r.path, n):]
	chain := make([]string, 0, maxCycleSteps+2)
	for _, step := range steps[:min(len(steps), maxCycleSteps)] {
		chain = append(chain, quoted(step.String()))
	}
	if len(steps) > maxCycleSteps {
		chain = append(chain, "…")
	}
	return &failure{kind: ErrCycle, detail: " leads to " + strings.Join(append(chain, quoted(n.String())), " → ")}
}

func (r *resolver) expand(n node) (string, error) {
	source, _ := r.resource(n.resource)
	raw := source.Env[n.key]
	if len(raw) > MaxValueBytes {
		return "", valueTooLarge(n)
	}
	if err := r.charge(len(n.key) + len(raw)); err != nil {
		return "", err
	}
	if _, err := Parse(raw); err != nil {
		return "", r.malformed(n, err)
	}
	replaced := 0
	value, err := Render(raw, func(ref Ref) (string, error) {
		replacement, refErr := r.reference(ref)
		if refErr != nil {
			return "", refErr
		}
		if replaced += len(replacement); replaced > MaxValueBytes {
			return "", valueTooLarge(n)
		}
		return replacement, r.charge(len(replacement))
	})
	if err != nil {
		return "", err
	}
	if len(value) > MaxValueBytes {
		return "", valueTooLarge(n)
	}
	return value, nil
}

// malformed names the variable n that Parse refused with err, and quotes the reference when self holds it.
func (r *resolver) malformed(n node, err error) error {
	detail := ": in the value of " + quoted(n.String())
	if n.resource == r.self {
		detail += strings.TrimPrefix(err.Error(), ErrMalformed.Error())
	}
	return &failure{kind: ErrMalformed, detail: detail}
}

func valueTooLarge(n node) error {
	return &failure{
		kind:   ErrValueTooLarge,
		detail: fmt.Sprintf(": the value of %s is over %d bytes", quoted(n.String()), MaxValueBytes),
	}
}

// quoted is text as an error detail shows it, cut to maxDetailText bytes.
func quoted(text string) string {
	if len(text) <= maxDetailText {
		return text
	}
	return strings.ToValidUTF8(text[:maxDetailText], "") + "…"
}

// charge counts size bytes before they are held, and refuses a total over MaxTotalBytes.
func (r *resolver) charge(size int) error {
	r.total += size
	if r.total > MaxTotalBytes {
		return ErrTotalTooLarge
	}
	return nil
}

// resource is what a reference to name reads.
func (r *resolver) resource(name string) (Target, bool) {
	if name == r.self {
		return r.target, true
	}
	target, ok := r.env.Resources[name]
	return target, ok
}

func (r *resolver) reference(ref Ref) (string, error) {
	if ref.IsSecret() {
		if !r.env.Secrets[ref.Key] {
			return "", &failure{kind: ErrUnknownSecret, detail: " refers to " + quoted(ref.String())}
		}
		return ref.String(), nil
	}
	target, ok := r.resource(ref.Source)
	if !ok {
		return "", &failure{kind: ErrUnknownResource, detail: " refers to " + quoted(ref.String())}
	}
	for _, output := range Outputs(ref.Source, target) {
		if output.Key == ref.Key {
			return output.Value, nil
		}
	}
	if _, ok = target.Env[ref.Key]; !ok {
		return "", &failure{kind: ErrUnknownOutput, detail: " refers to " + quoted(ref.String())}
	}
	return r.variable(node{resource: ref.Source, key: ref.Key})
}
