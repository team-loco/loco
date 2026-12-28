package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type registryFixture struct {
	registry         *registry
	mu               sync.Mutex
	manifests, blobs map[string][]byte
	uploads          map[string][]byte
	writes           int
	basic            bool
}

func testRegistry(t *testing.T) *registryFixture {
	t.Helper()
	fixture := &registryFixture{
		manifests: map[string][]byte{},
		blobs:     map[string][]byte{},
		uploads:   map[string][]byte{},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		if ref, ok := strings.CutPrefix(request.URL.Path, "/storage/"); ok {
			assert.Empty(t, request.Header.Get("Authorization"))
			writeResponse(t, w, fixture.blobs[ref])
			return
		}
		if fixture.basic && request.Header.Get("Authorization") == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if request.URL.Path == pingPath {
			w.WriteHeader(http.StatusOK)
			return
		}
		path := strings.TrimPrefix(request.URL.Path, "/v2/")
		if _, upload, ok := strings.Cut(path, "/blobs/uploads/"); ok {
			if request.Method == http.MethodPost {
				w.Header().Set("Location", request.URL.Path+strconv.Itoa(len(fixture.uploads)))
				fixture.uploads[strconv.Itoa(len(fixture.uploads))] = nil
				w.WriteHeader(http.StatusAccepted)
				return
			}
			data, err := io.ReadAll(request.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fixture.uploads[upload] = append(fixture.uploads[upload], data...)
			if request.Method == http.MethodPatch {
				w.Header().Set("Location", request.URL.Path)
				w.WriteHeader(http.StatusAccepted)
				return
			}
			fixture.blobs[request.URL.Query().Get(fieldDigest)] = fixture.uploads[upload]
			w.WriteHeader(http.StatusCreated)
			return
		}
		if _, ref, ok := strings.Cut(path, "/blobs/"); ok {
			if data, found := fixture.blobs[ref]; found {
				if request.Method == http.MethodHead {
					w.Header().Set("Content-Length", strconv.Itoa(len(data)))
					w.WriteHeader(http.StatusOK)
					return
				}
				w.Header().Set("Location", "/storage/"+digest(data))
				w.WriteHeader(http.StatusTemporaryRedirect)
				return
			}
		}
		if repository, ref, ok := strings.Cut(path, "/manifests/"); ok {
			key := repository + "@" + ref
			if request.Method == http.MethodPut {
				data, err := io.ReadAll(request.Body)
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				fixture.manifests[key] = data
				fixture.manifests[repository+"@"+digest(data)] = data
				fixture.writes++
				w.WriteHeader(http.StatusCreated)
				return
			}
			if data, found := fixture.manifests[key]; found {
				w.Header().Set("Content-Type", manifestType)
				writeResponse(t, w, data)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		writeResponse(t, w, []byte(`{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`))
	}))
	t.Cleanup(server.Close)
	fixture.registry = testClient(server)
	fixture.registry.repository = "example/platform"
	return fixture
}

const (
	pingPath     = "/v2/"
	tokenPath    = "/token"
	testUsername = "publisher"
	testPassword = "credential"
)

func testClient(server *httptest.Server) *registry {
	return &registry{host: strings.TrimPrefix(server.URL, "http://"), transport: server.Client().Transport}
}

func TestRegistryPublishAndEnsureContent(t *testing.T) {
	t.Parallel()
	fixture := testRegistry(t)
	r := fixture.registry
	ctx := context.Background()
	data := mustArchive(t, map[string][]byte{"a": []byte("one")})
	ref, err := r.ensure(
		ctx,
		"example/chart",
		fixtureVersion,
		data,
		object{fieldVersion: fixtureVersion},
		helmLayerType,
	)
	require.NoError(t, err)
	again, err := r.ensure(
		ctx,
		"example/chart",
		fixtureVersion,
		data,
		object{fieldVersion: fixtureVersion},
		helmLayerType,
	)
	require.NoError(t, err)
	require.Equal(t, ref, again)
	require.Equal(t, 1, fixture.writes)
	_, err = r.ensure(
		ctx,
		"example/chart",
		fixtureVersion,
		mustArchive(t, map[string][]byte{"a": []byte("changed"), "new": []byte("new")}),
		object{},
		layerType,
	)
	require.ErrorContains(t, err, "bump its version")
	item := artifact{version: fixtureVersion, data: data, config: object{}, mediaType: layerType}
	_, err = r.publish(ctx, "example/chart", fixtureVersion, item, false)
	require.ErrorContains(t, err, "immutable release already exists")
	_, err = r.publish(ctx, "example/chart", fixtureVersion, item, true)
	require.NoError(t, err)
	require.Equal(t, 2, fixture.writes)
}

func TestRegistryAbsenceRequiresStructuredConfirmation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, body string
		status     int
		wantError  bool
	}{
		{"missing", `{"errors":[{"code":"MANIFEST_UNKNOWN"}]}`, 404, false},
		{"unknown-name", `{"errors":[{"code":"NAME_UNKNOWN"}]}`, 404, false},
		{"unknown-blob", `{"errors":[{"code":"BLOB_UNKNOWN"}]}`, 404, false},
		{"html", "not found", 404, true},
		{"empty", "{}", 404, true},
		{"denied", `{"errors":[{"code":"DENIED"}]}`, 404, true},
		{"server-error", "", 500, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				if request.URL.Path == pingPath {
					return
				}
				w.WriteHeader(test.status)
				writeResponse(t, w, []byte(test.body))
			}))
			defer server.Close()
			ref, err := testClient(server).manifest(context.Background(), "example/chart", fixtureVersion, true)
			if test.wantError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Empty(t, ref)
			}
		})
	}
}

func TestRegistryAbsenceAcceptsADeniedRepositoryToken(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, path string
		wantError  bool
	}{
		{"token", tokenPath, false},
		{"manifest", "/v2/example/chart/manifests/" + fixtureVersion, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var server *httptest.Server
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == test.path {
					w.WriteHeader(http.StatusForbidden)
					writeResponse(t, w, []byte(
						`{"errors":[{"code":"DENIED","message":"requested access to the resource is denied"}]}`,
					))
					return
				}
				if r.URL.Path == tokenPath {
					writeResponse(t, w, []byte(`{"token":"access-token"}`))
					return
				}
				if r.Header.Get("Authorization") == "" {
					w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm=%q,service=%q`,
						server.URL+tokenPath, strings.TrimPrefix(server.URL, "http://")))
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer server.Close()
			ref, err := testClient(server).manifest(context.Background(), "example/chart", fixtureVersion, true)
			if test.wantError {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Empty(t, ref)
		})
	}
}

func TestRegistryAuthentication(t *testing.T) {
	t.Parallel()
	for _, scheme := range []string{"Basic", fixtureBearer} {
		t.Run(scheme, func(t *testing.T) {
			var server *httptest.Server
			basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("publisher:credential"))
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/token" {
					assert.Equal(t, basic, r.Header.Get("Authorization"))
					assert.Equal(t, "repository:example/chart:pull", r.URL.Query().Get("scope"))
					writeResponse(t, w, []byte(`{"token":"access-token"}`))
					return
				}
				want := basic
				if scheme == fixtureBearer {
					want = "Bearer access-token"
				}
				if r.Header.Get("Authorization") != want {
					challenge := `Basic realm="registry"`
					if scheme == fixtureBearer {
						challenge = fmt.Sprintf(
							`Bearer realm=%q,service=%q`,
							server.URL+"/token",
							strings.TrimPrefix(server.URL, "http://"),
						)
					}
					w.Header().Set("WWW-Authenticate", challenge)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				writeResponse(t, w, []byte("manifest"))
			}))
			defer server.Close()
			r := testClient(server)
			r.username, r.password = testUsername, testPassword
			ref, err := r.manifest(context.Background(), "example/chart", fixtureVersion, false)
			require.NoError(t, err)
			require.Equal(t, digest([]byte("manifest")), ref)
		})
	}
}

func TestRegistryRejectsUnexpectedAuthenticationAndUploadLocations(t *testing.T) {
	t.Parallel()
	const authentication = "authentication"
	for _, operation := range []string{authentication, "upload"} {
		t.Run(operation, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				switch {
				case operation == authentication:
					w.Header().
						Set("WWW-Authenticate", `Bearer realm="https://unexpected.invalid/token",service="wrong"`)
					w.WriteHeader(http.StatusUnauthorized)
				case request.Method == http.MethodPost:
					w.Header().Set("Location", "https://unexpected.invalid/upload")
					w.WriteHeader(http.StatusAccepted)
				case request.URL.Path != pingPath:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			r := testClient(server)
			var err error
			if operation == authentication {
				_, err = r.manifest(context.Background(), "example/chart", fixtureVersion, false)
			} else {
				_, err = r.publish(
					context.Background(),
					"example/chart",
					fixtureVersion,
					artifact{version: fixtureVersion, data: []byte("layer"), config: object{}, mediaType: layerType},
					true,
				)
			}
			require.ErrorContains(t, err, "unexpected registry")
		})
	}
}

const (
	indexPlatform     = "platform"
	indexArchitecture = "architecture"
)

func TestRegistryImagePlatforms(t *testing.T) {
	t.Parallel()
	for _, architectures := range [][]string{{archAMD64, archARM64}, {archAMD64}, {archAMD64, archARM64, archARM64}} {
		t.Run(strings.Join(architectures, "-"), func(t *testing.T) {
			fixture := testRegistry(t)
			manifests := []object{}
			for _, architecture := range architectures {
				manifests = append(
					manifests,
					object{indexPlatform: object{"os": linuxOS, indexArchitecture: architecture}},
				)
			}
			data := encoded(object{"manifests": manifests})
			ref := digest(data)
			fixture.manifests["example/image@"+ref] = data
			err := fixture.registry.requireImagePlatforms(context.Background(), "example/image", ref)
			if len(architectures) == 2 {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "exactly one")
			}
		})
	}
}

func TestRegistryRejectsIncorrectManifestDigest(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeResponse(t, w, []byte("different"))
	}))
	defer server.Close()
	requested := "sha256:" + strings.Repeat("a", 64)
	_, err := testClient(server).manifest(context.Background(), "example/chart", requested, false)
	require.ErrorContains(t, err, "does not match requested digest")
}

func TestRegistryManifestUsesCorrectMediaTypes(t *testing.T) {
	t.Parallel()
	fixture := testRegistry(t)
	data := mustArchive(t, map[string][]byte{"a": []byte("a")})
	for _, mediaType := range []string{layerType, helmLayerType} {
		ref, err := fixture.registry.publish(
			context.Background(),
			"example/chart",
			fixtureVersion,
			artifact{version: fixtureVersion, data: data, config: object{}, mediaType: mediaType},
			true,
		)
		require.NoError(t, err)
		var manifest struct {
			Config struct {
				MediaType string `json:"mediaType"`
			} `json:"config"`
		}
		require.NoError(t, json.Unmarshal(fixture.manifests["example/chart@"+ref], &manifest))
		want := "application/vnd.oci.image.config.v1+json"
		if mediaType == helmLayerType {
			want = "application/vnd.cncf.helm.config.v1+json"
		}
		require.Equal(t, want, manifest.Config.MediaType)
	}
}

func writeResponse(t *testing.T, w http.ResponseWriter, data []byte) {
	t.Helper()
	if _, err := w.Write(data); err != nil {
		t.Error(err)
	}
}

const chartFile = "chart/Chart.yaml"

func TestRegistryEnsureComparesPublishedFiles(t *testing.T) {
	t.Parallel()
	fixture := testRegistry(t)
	fixture.basic = true
	fixture.registry.username, fixture.registry.password = testUsername, testPassword
	layer := mustArchive(t, map[string][]byte{chartFile: []byte("name: chart"), "chart/removed": []byte("old")})
	fixture.blobs[digest(layer)] = layer
	manifest := encoded(object{
		"layers":      []any{object{fieldDigest: digest(layer), "size": len(layer)}},
		"annotations": object{"io.loco.platform.content": digest(layer)},
	})
	fixture.manifests["example/chart@"+fixtureVersion] = manifest
	fixture.manifests["example/chart@"+digest(manifest)] = manifest
	ctx := context.Background()

	ref, err := fixture.registry.ensure(ctx, "example/chart", fixtureVersion, layer, object{}, helmLayerType)
	require.NoError(t, err)
	require.Equal(t, digest(manifest), ref)

	changed := mustArchive(t, map[string][]byte{chartFile: []byte("name: other"), "chart/added": []byte("new")})
	_, err = fixture.registry.ensure(ctx, "example/chart", fixtureVersion, changed, object{}, helmLayerType)
	require.ErrorContains(t, err, "bump its version; differing files: chart/Chart.yaml, chart/added, chart/removed")
	require.Zero(t, fixture.writes)
}

func TestRegistryVerifyWritesNothingForAbsentVersion(t *testing.T) {
	t.Parallel()
	fixture := testRegistry(t)
	layer := mustArchive(t, map[string][]byte{chartFile: []byte("name: chart")})

	found, err := fixture.registry.verify(context.Background(), "example/chart", fixtureVersion, layer)
	require.NoError(t, err)
	require.Empty(t, found)
	require.Zero(t, fixture.writes)
}
