package imageresolver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/team-loco/loco/internal/workloadplatform"
)

const requiredOS, requiredArchitecture, armArchitecture = "linux", "amd64", "arm64"

func newRegistry(t *testing.T) string {
	t.Helper()
	handler := registry.New()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse registry url: %v", err)
	}
	return parsed.Host
}

func platformImage(t *testing.T, os, arch string) v1.Image {
	t.Helper()
	img, err := random.Image(64, 1)
	if err != nil {
		t.Fatalf("random image: %v", err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatalf("config file: %v", err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS = os
	cfg.Architecture = arch
	withPlatform, err := mutate.ConfigFile(img, cfg)
	if err != nil {
		t.Fatalf("mutate config: %v", err)
	}
	return withPlatform
}

func pushImage(t *testing.T, host, repo string, img v1.Image) name.Reference {
	t.Helper()
	ref, err := name.ParseReference(host + "/" + repo + ":latest")
	if err != nil {
		t.Fatalf("parse reference: %v", err)
	}
	if writeErr := remote.Write(ref, img); writeErr != nil {
		t.Fatalf("push image: %v", writeErr)
	}
	return ref
}

func pushIndex(t *testing.T, host, repo string, platforms ...v1.Platform) name.Reference {
	t.Helper()
	var index v1.ImageIndex = empty.Index
	for _, p := range platforms {
		img := platformImage(t, p.OS, p.Architecture)
		platform := p
		index = mutate.AppendManifests(index, mutate.IndexAddendum{
			Add:      img,
			Platform: &platform,
		})
	}
	ref, err := name.ParseReference(host + "/" + repo + ":latest")
	if err != nil {
		t.Fatalf("parse reference: %v", err)
	}
	if writeErr := remote.WriteIndex(ref, index); writeErr != nil {
		t.Fatalf("push index: %v", writeErr)
	}
	return ref
}

func TestResolve(t *testing.T) {
	host := newRegistry(t)
	resolver := New(10*time.Second, 1<<30, workloadplatform.AMD64)

	amd64Image := platformImage(t, "linux", "amd64")
	armImage := platformImage(t, "linux", armArchitecture)
	amd64Platform := v1.Platform{OS: requiredOS, Architecture: requiredArchitecture}
	armPlatform := v1.Platform{OS: requiredOS, Architecture: armArchitecture}
	amd64Ref := pushImage(t, host, "single/amd64", amd64Image)
	armRef := pushImage(t, host, "single/arm64", armImage)
	multiRef := pushIndex(t, host, "multi/amd64", armPlatform, amd64Platform)
	armOnlyRef := pushIndex(t, host, "multi/arm64", armPlatform)

	tests := []struct {
		name    string
		ref     name.Reference
		wantErr error
	}{
		{name: "amd64 image", ref: amd64Ref},
		{name: "arm64 image", ref: armRef, wantErr: ErrPlatformUnsupported},
		{name: "index with amd64", ref: multiRef},
		{name: "index without amd64", ref: armOnlyRef, wantErr: ErrPlatformUnsupported},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			digest, err := resolver.Resolve(ctx, tt.ref)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			want, headErr := remote.Head(tt.ref)
			if headErr != nil {
				t.Fatalf("head: %v", headErr)
			}
			if digest.Digest != want.Digest.String() {
				t.Fatalf("digest = %s, want %s", digest.Digest, want.Digest)
			}
		})
	}
}

func TestResolveMissingImage(t *testing.T) {
	host := newRegistry(t)
	ref, err := name.ParseReference(host + "/missing/app:latest")
	if err != nil {
		t.Fatalf("parse reference: %v", err)
	}
	resolver := New(10*time.Second, 1<<30, workloadplatform.AMD64)
	ctx := context.Background()
	if _, resolveErr := resolver.Resolve(ctx, ref); resolveErr == nil {
		t.Fatal("resolve of a missing image succeeded")
	}
}

func TestResolveTagAndDigestUsesDigest(t *testing.T) {
	host := newRegistry(t)
	pinnedImage := platformImage(t, "linux", "amd64")
	movedImage := platformImage(t, "linux", "amd64")
	tagRef := pushImage(t, host, "moving/app", pinnedImage)
	pinnedDigest, err := pinnedImage.Digest()
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	pushImage(t, host, "moving/app", movedImage)

	ref, err := name.ParseReference(tagRef.Name() + "@" + pinnedDigest.String())
	if err != nil {
		t.Fatalf("parse reference: %v", err)
	}
	resolver := New(10*time.Second, 1<<30, workloadplatform.AMD64)
	ctx := context.Background()
	digest, err := resolver.Resolve(ctx, ref)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if digest.Digest != pinnedDigest.String() {
		t.Fatalf("digest = %s, want %s", digest.Digest, pinnedDigest)
	}
}

type rawManifest []byte

func (m rawManifest) RawManifest() ([]byte, error) { return m, nil }
func (m rawManifest) MediaType() (types.MediaType, error) {
	var header struct {
		MediaType types.MediaType `json:"mediaType"`
	}
	err := json.Unmarshal(m, &header)
	return header.MediaType, err
}

func TestResolveSizeBudget(t *testing.T) {
	host := newRegistry(t)
	img := platformImage(t, "linux", "amd64")
	pushImage(t, host, "budget", img)
	manifest, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	const invalidSize = "invalid size"
	cfgSize := manifest.Config.Size
	layer := manifest.Layers[0]
	armManifest := manifest.DeepCopy()
	armManifest.Layers[0].Size = math.MaxInt64
	armRaw, err := json.Marshal(armManifest)
	if err != nil {
		t.Fatal(err)
	}
	armRef, err := name.ParseReference(host + "/budget:arm")
	if err != nil {
		t.Fatal(err)
	}
	if putErr := remote.Put(armRef, rawManifest(armRaw)); putErr != nil {
		t.Fatal(putErr)
	}
	armDigest, _, err := v1.SHA256(strings.NewReader(string(armRaw)))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		sizes []string
		limit int64
		want  string
	}{
		{"at limit", []string{"100"}, cfgSize + 100, ""},
		{
			"over limit",
			[]string{"101"},
			cfgSize + 100,
			fmt.Sprintf("image size %d bytes exceeds limit %d bytes", cfgSize+101, cfgSize+100),
		},
		{"repeated blob", []string{"100", "100"}, cfgSize + 100, ""},
		{"conflicting sizes", []string{"100", "101"}, cfgSize + 1000, "conflicting sizes"},
		{"negative", []string{"-1"}, cfgSize + 1000, invalidSize},
		{"zero", []string{"0"}, cfgSize + 1000, invalidSize},
		{"missing", []string{""}, cfgSize + 1000, invalidSize},
		{"null", []string{"null"}, cfgSize + 1000, invalidSize},
		{"fractional", []string{"1.5"}, cfgSize + 1000, "manifest"},
		{"integer overflow", []string{"9223372036854775808"}, cfgSize + 1000, "manifest"},
		{"total overflow", []string{"9223372036854775807"}, math.MaxInt64, "overflow"},
	}
	for _, tt := range tests {
		for _, index := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/index=%t", tt.name, index), func(t *testing.T) {
				var layers []string
				for _, size := range tt.sizes {
					sizeField := ""
					if size != "" {
						sizeField = `,"size":` + size
					}
					layers = append(
						layers,
						fmt.Sprintf(`{"mediaType":%q,"digest":%q%s}`, layer.MediaType, layer.Digest, sizeField),
					)
				}
				config, err := json.Marshal(manifest.Config)
				if err != nil {
					t.Fatal(err)
				}
				raw := rawManifest(
					fmt.Sprintf(
						`{"schemaVersion":2,"mediaType":%q,"config":%s,"layers":[%s]}`,
						manifest.MediaType,
						config,
						strings.Join(layers, ","),
					),
				)
				ref, err := name.ParseReference(host + "/budget:test")
				if err != nil {
					t.Fatal(err)
				}
				if putErr := remote.Put(ref, raw); putErr != nil {
					t.Fatal(putErr)
				}
				wantDigest, _, err := v1.SHA256(strings.NewReader(string(raw)))
				if err != nil {
					t.Fatal(err)
				}
				if index {
					idx := v1.IndexManifest{
						SchemaVersion: 2,
						MediaType:     types.OCIImageIndex,
						Manifests: []v1.Descriptor{
							{
								MediaType: manifest.MediaType,
								Digest:    armDigest,
								Size:      int64(len(armRaw)),
								Platform:  &v1.Platform{OS: requiredOS, Architecture: armArchitecture},
							},
							{
								MediaType: manifest.MediaType,
								Digest:    wantDigest,
								Size:      int64(len(raw)),
								Platform:  &v1.Platform{OS: requiredOS, Architecture: requiredArchitecture},
							},
						},
					}
					raw, err = json.Marshal(idx)
					if err != nil {
						t.Fatal(err)
					}
					if putErr := remote.Put(ref, raw); putErr != nil {
						t.Fatal(putErr)
					}
					wantDigest, _, err = v1.SHA256(strings.NewReader(string(raw)))
					if err != nil {
						t.Fatal(err)
					}
				}
				got, err := New(10*time.Second, tt.limit, workloadplatform.AMD64).Resolve(t.Context(), ref)
				if tt.want != "" {
					if err == nil || !strings.Contains(err.Error(), tt.want) {
						t.Fatalf("resolve = %q, %v; want %q", got, err, tt.want)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if got.Digest != wantDigest.String() {
					t.Fatalf("digest = %s, want %s", got.Digest, wantDigest)
				}
			})
		}
	}
}

func TestResolveIndexChecksConfigPlatform(t *testing.T) {
	host := newRegistry(t)
	// An index's platform label does not replace checking the image config.
	index := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{
		Add: platformImage(
			t,
			"linux",
			armArchitecture,
		),
		Platform: &v1.Platform{OS: requiredOS, Architecture: requiredArchitecture},
	})
	ref, err := name.ParseReference(host + "/mislabeled:latest")
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(ref, index); err != nil {
		t.Fatal(err)
	}
	if _, err := New(
		10*time.Second,
		1<<30,
		workloadplatform.AMD64,
	).Resolve(t.Context(), ref); !errors.Is(
		err,
		ErrPlatformUnsupported,
	) {
		t.Fatalf("resolve mislabeled index: %v", err)
	}
}

func TestResolveChecksEveryRuntimeVariant(t *testing.T) {
	host := newRegistry(t)
	img := platformImage(t, requiredOS, requiredArchitecture)
	ref := pushImage(t, host, "variants", img)
	manifest, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	first, err := remote.Head(ref)
	if err != nil {
		t.Fatal(err)
	}
	secondImage := platformImage(t, requiredOS, requiredArchitecture)
	pushImage(t, host, "variants", secondImage)
	secondBase, err := secondImage.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	// Both variants fit separately, even though their combined size exceeds the limit.
	limit := max(manifest.Config.Size+manifest.Layers[0].Size, secondBase.Config.Size+secondBase.Layers[0].Size)
	for _, oversized := range []bool{false, true} {
		for _, layout := range []struct {
			name             string
			nested, implicit bool
		}{
			{name: "direct"},
			{name: "nested", nested: true},
			{name: "implicit platform", implicit: true},
		} {
			t.Run(fmt.Sprintf("oversized=%t/%s", oversized, layout.name), func(t *testing.T) {
				secondManifest := secondBase.DeepCopy()
				if oversized {
					secondManifest.Layers[0].Size = limit + 1
				}
				raw, marshalErr := json.Marshal(secondManifest)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				if putErr := remote.Put(ref, rawManifest(raw)); putErr != nil {
					t.Fatal(putErr)
				}
				second, headErr := remote.Head(ref)
				if headErr != nil {
					t.Fatal(headErr)
				}
				index := v1.IndexManifest{SchemaVersion: 2, MediaType: types.OCIImageIndex, Manifests: []v1.Descriptor{
					{
						MediaType: first.MediaType,
						Digest:    first.Digest,
						Size:      first.Size,
						Platform:  &v1.Platform{OS: requiredOS, Architecture: requiredArchitecture},
					},
					{
						MediaType: second.MediaType,
						Digest:    second.Digest,
						Size:      second.Size,
						Platform:  &v1.Platform{OS: requiredOS, Architecture: requiredArchitecture, Variant: "v3"},
					},
				}}
				if layout.implicit {
					index.Manifests[1].Platform = nil
					index.Manifests[0], index.Manifests[1] = index.Manifests[1], index.Manifests[0]
				}
				raw, marshalErr = json.Marshal(index)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				if putErr := remote.Put(ref, rawManifest(raw)); putErr != nil {
					t.Fatal(putErr)
				}
				if layout.nested {
					child, childErr := remote.Head(ref)
					if childErr != nil {
						t.Fatal(childErr)
					}
					index.Manifests = []v1.Descriptor{
						{
							MediaType: child.MediaType,
							Digest:    child.Digest,
							Size:      child.Size,
							Platform:  &v1.Platform{OS: requiredOS, Architecture: requiredArchitecture},
						},
					}
					raw, marshalErr = json.Marshal(index)
					if marshalErr != nil {
						t.Fatal(marshalErr)
					}
					if putErr := remote.Put(ref, rawManifest(raw)); putErr != nil {
						t.Fatal(putErr)
					}
				}
				root, headErr := remote.Head(ref)
				if headErr != nil {
					t.Fatal(headErr)
				}
				digest, resolveErr := New(10*time.Second, limit, workloadplatform.AMD64).Resolve(t.Context(), ref)
				if oversized {
					if _, ok := errors.AsType[*SizeLimitError](resolveErr); !ok {
						t.Fatalf("resolve = %s, %v, want size limit error", digest.Digest, resolveErr)
					}
					return
				}
				if resolveErr != nil {
					t.Fatal(resolveErr)
				}
				if digest.Digest != root.Digest.String() {
					t.Fatalf("digest = %s, want root %s", digest.Digest, root.Digest)
				}
			})
		}
	}
}

func TestResolveConfiguredPlatform(t *testing.T) {
	host := newRegistry(t)
	for _, target := range []workloadplatform.Platform{workloadplatform.AMD64, workloadplatform.ARM64} {
		t.Run(string(target), func(t *testing.T) {
			resolver := New(10*time.Second, 1<<30, target)
			for _, arch := range []string{"amd64", armArchitecture} {
				ref := pushImage(t, host, "configured-"+arch, platformImage(t, "linux", arch))
				_, err := resolver.Resolve(t.Context(), ref)
				if arch == target.Architecture() {
					if err != nil {
						t.Fatal(err)
					}
				} else if !errors.Is(err, ErrPlatformUnsupported) {
					t.Fatalf("%s image for %s: %v", arch, target, err)
				}
			}
			ref := pushIndex(
				t,
				host,
				"configured-index",
				v1.Platform{OS: "linux", Architecture: "amd64"},
				v1.Platform{OS: "linux", Architecture: armArchitecture},
			)
			if _, err := resolver.Resolve(t.Context(), ref); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestResolveCommandDefaults(t *testing.T) {
	host := newRegistry(t)
	resolver := New(10*time.Second, 1<<30, workloadplatform.AMD64)
	command := []string{"/app/server", "an entry with spaces"}
	args := []string{"--port=8080", "", "--name=hello world"}
	web := map[string]struct{}{"8443/tcp": {}, "8080/tcp": {}}
	tests := []struct {
		name                  string
		configs               []v1.Config
		wantCommand, wantArgs []string
		wantPort              int32
		wantVolumes           []string
	}{
		{
			name:        "volumes of one variant",
			configs:     []v1.Config{{}, {Volumes: map[string]struct{}{"/data": {}}}, {}},
			wantVolumes: []string{"/data"},
		},
		{
			name: "volumes differ",
			configs: []v1.Config{
				{Volumes: map[string]struct{}{"/data/db": {}}}, {Volumes: map[string]struct{}{"/data/configdb": {}}},
			},
			wantVolumes: []string{"/data/configdb", "/data/db"},
		},
		{name: "port", configs: []v1.Config{{ExposedPorts: web}}, wantPort: 8080},
		{name: "ports agree", configs: []v1.Config{{ExposedPorts: web}, {ExposedPorts: web}}, wantPort: 8080},
		{
			name:    "ports differ",
			configs: []v1.Config{{ExposedPorts: web}, {ExposedPorts: map[string]struct{}{"3000/tcp": {}}}},
		},
		{name: "single", configs: []v1.Config{{Entrypoint: command, Cmd: args}}, wantCommand: command, wantArgs: args},
		{name: "none", configs: []v1.Config{{}}},
		{
			name:        "agree",
			configs:     []v1.Config{{Entrypoint: command, Cmd: args}, {Entrypoint: command, Cmd: args}},
			wantCommand: command,
			wantArgs:    args,
		},
		{
			name:     "command differs",
			configs:  []v1.Config{{Entrypoint: command, Cmd: args}, {Entrypoint: []string{"/other"}, Cmd: args}},
			wantArgs: args,
		},
		{
			name:        "args differ",
			configs:     []v1.Config{{Entrypoint: command, Cmd: args}, {Entrypoint: command, Cmd: []string{"other"}}},
			wantCommand: command,
		},
		{
			name:    "missing variant defaults",
			configs: []v1.Config{{Entrypoint: command, Cmd: args}, {}, {Entrypoint: command, Cmd: args}},
		},
	}
	for _, tt := range tests {
		for _, nested := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/nested=%t", tt.name, nested), func(t *testing.T) {
				var index v1.ImageIndex = empty.Index
				var single v1.Image
				for i, config := range tt.configs {
					img, err := mutate.ConfigFile(
						empty.Image,
						&v1.ConfigFile{OS: requiredOS, Architecture: requiredArchitecture, Config: config},
					)
					if err != nil {
						t.Fatal(err)
					}
					single = img
					var platform *v1.Platform
					if i%2 == 0 {
						platform = &v1.Platform{OS: requiredOS, Architecture: requiredArchitecture}
					}
					index = mutate.AppendManifests(index, mutate.IndexAddendum{Add: img, Platform: platform})
				}
				index = mutate.AppendManifests(index, mutate.IndexAddendum{
					Add:      platformImage(t, requiredOS, armArchitecture),
					Platform: &v1.Platform{OS: requiredOS, Architecture: armArchitecture},
				})
				if nested {
					index = mutate.AppendManifests(empty.Index, mutate.IndexAddendum{Add: index})
				}
				ref, err := name.ParseReference(host + "/defaults:test")
				if err != nil {
					t.Fatal(err)
				}
				if len(tt.configs) == 1 && !nested {
					err = remote.Write(ref, single)
				} else {
					err = remote.WriteIndex(ref, index)
				}
				if err != nil {
					t.Fatal(err)
				}
				got, err := resolver.Resolve(t.Context(), ref)
				if err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(got.Entrypoint, tt.wantCommand) || !slices.Equal(got.Cmd, tt.wantArgs) {
					t.Fatalf("defaults = %q, %q; want %q, %q", got.Entrypoint, got.Cmd, tt.wantCommand, tt.wantArgs)
				}
				if got.Port != tt.wantPort {
					t.Fatalf("port = %d, want %d", got.Port, tt.wantPort)
				}
				if !slices.Equal(got.Volumes, tt.wantVolumes) {
					t.Fatalf("volumes = %q, want %q", got.Volumes, tt.wantVolumes)
				}
			})
		}
	}
}
