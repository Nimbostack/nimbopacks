package push

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/registry"
)

type file struct {
	name string
	data []byte
}

// testArchive returns the files of a two-architecture tarball laid out as apko
// writes it. Both images share their first layer.
func testArchive() []file {
	var files []file
	var manifests, scanned []string
	add := func(name string, data []byte) {
		for _, f := range files {
			if f.name == name {
				return
			}
		}
		files = append(files, file{name, data})
	}
	for _, arch := range []string{"amd64", "arm64"} {
		config := []byte(`{"architecture":"` + arch + `","os":"linux"}`)
		add(sum(config).String(), config)
		var layers, names []string
		for _, layer := range [][]byte{[]byte("shared layer"), []byte("layer for " + arch)} {
			name := sum(layer).Hex + ".tar.gz"
			add(name, layer)
			names = append(names, `"`+name+`"`)
			layers = append(layers, fmt.Sprintf(`{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","size":%d,"digest":%q}`, len(layer), sum(layer)))
		}
		// The spacing must survive the push: the digest covers it.
		manifest := fmt.Appendf(nil, `{ "schemaVersion":2, "mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","size":%d,"digest":%q},"layers":[%s]}`,
			len(config), sum(config), strings.Join(layers, ","))
		add(sum(manifest).String(), manifest)
		manifests = append(manifests, fmt.Sprintf(`{"mediaType":"application/vnd.oci.image.manifest.v1+json","size":%d,"digest":%q,"platform":{"architecture":%q,"os":"linux"}}`, len(manifest), sum(manifest), arch))
		scanned = append(scanned, fmt.Sprintf(`{"Config":%q,"RepoTags":["app:latest-%s"],"Layers":[%s]}`, sum(config), arch, strings.Join(names, ",")))
	}
	add("manifest.json", []byte("["+strings.Join(scanned, ",")+"]"))
	add("index.json", []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[`+strings.Join(manifests, ",")+`]}`))
	return files
}

func writeArchive(t *testing.T, files []file) string {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: f.name, Size: int64(len(f.data)), Mode: 0o600}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "image.tar")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// testRegistry starts an in-memory registry and returns its host and a log of
// the requests that changed it.
func testRegistry(t *testing.T, refuse func(*http.Request) bool) (string, *[]string) {
	t.Helper()
	// Keep the developer's own registry logins out of the test.
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	writes := &[]string{}
	h := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			*writes = append(*writes, r.Method+" "+r.URL.Path)
		}
		if refuse != nil && refuse(r) {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://"), writes
}

func get(t *testing.T, url string) ([]byte, http.Header) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %s, %v", url, res.Status, err)
	}
	return data, res.Header
}

func TestArchive_PushesTheSameBytes(t *testing.T) {
	host, writes := testRegistry(t, nil)
	files := testArchive()
	digest, err := Archive(t.Context(), writeArchive(t, files), host+"/team/app:1", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + host + "/v2/team/app/"
	index, header := get(t, base+"manifests/1")
	if want := files[len(files)-1].data; !bytes.Equal(index, want) {
		t.Errorf("index = %s\nwant    %s", index, want)
	}
	if got := header.Get("Docker-Content-Digest"); got != digest || got != sum(index).String() {
		t.Errorf("registry digest %s, returned %s", got, digest)
	}
	var manifests int
	for _, f := range files[:len(files)-2] {
		kind, name := "blobs/", "sha256:"+strings.TrimSuffix(strings.TrimPrefix(f.name, "sha256:"), ".tar.gz")
		if bytes.Contains(f.data, []byte("schemaVersion")) {
			kind = "manifests/"
			manifests++
		}
		if got, _ := get(t, base+kind+name); !bytes.Equal(got, f.data) {
			t.Errorf("%s differs in the registry", f.name)
		}
	}
	if manifests != 2 {
		t.Errorf("checked %d image manifests, want 2", manifests)
	}
	if last := (*writes)[len(*writes)-1]; last != "PUT /v2/team/app/manifests/1" {
		t.Errorf("the tag must move last, but the last write was %s", last)
	}
}

func TestArchive_RefusesBadArchives(t *testing.T) {
	replace := func(files []file, match, old, repl string) []file {
		for i, f := range files {
			if strings.HasSuffix(f.name, match) && bytes.Contains(f.data, []byte(old)) {
				files[i].data = bytes.Replace(f.data, []byte(old), []byte(repl), 1)
				return files
			}
		}
		panic("nothing to replace")
	}
	tests := []struct {
		name string
		edit func([]file) []file
		want string
	}{
		{"altered layer", func(f []file) []file { return replace(f, ".tar.gz", "amd64", "evil!") }, "has digest"},
		{"altered config", func(f []file) []file { return replace(f, "", `"os":"linux"`, `"os":"other"`) }, "has digest"},
		{"altered image manifest", func(f []file) []file { return replace(f, "", `{ "schemaVersion"`, `{"schemaVersion"`) }, "has digest"},
		{"wrong manifest size", func(f []file) []file { return replace(f, "index.json", `"size":`, `"size":1`) }, "index.json says"},
		{"missing layer", func(f []file) []file { return f[1:] }, "it has no"},
		{"file twice", func(f []file) []file { return append(f, f[0]) }, "twice"},
		{"scanned image is another", func(f []file) []file { return replace(f, "manifest.json", "sha256:", "sha256:0") }, "describe different images"},
		{"only one image scanned", func(f []file) []file {
			var all []json.RawMessage
			if err := json.Unmarshal(f[len(f)-2].data, &all); err != nil {
				panic(err)
			}
			f[len(f)-2].data = []byte("[" + string(all[0]) + "]")
			return f
		}, "describe different images"},
		{"second manifest.json", func(f []file) []file { return append(f, file{"./manifest.json", []byte("[]")}) }, "not part of the image"},
		{"no index", func(f []file) []file { return f[:len(f)-1] }, `it has no "index.json"`},
		{"not an index", func(f []file) []file { return replace(f, "index.json", "image.index", "image.manifest") }, "not an image index"},
		{"huge index", func(f []file) []file {
			f[len(f)-1].data = bytes.Repeat([]byte(" "), maxJSON+1)
			return f
		}, "the limit is"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host, writes := testRegistry(t, nil)
			_, err := Archive(t.Context(), writeArchive(t, tt.edit(testArchive())), host+"/app:1", "", nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
			if len(*writes) > 0 {
				t.Errorf("sent %v before refusing", *writes)
			}
		})
	}
}

// A sparse entry is stored differently from how a tar reader presents it, so a
// scanner would read other bytes than the ones pushed.
func TestArchive_RefusesSparseEntries(t *testing.T) {
	files := testArchive()
	layer := files[1]
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for i, f := range files {
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: f.name, Size: int64(len(f.data)), Mode: 0o600}
		data := f.data
		if i == 1 {
			data = append(make([]byte, 512), layer.data...)
			copy(data, fmt.Sprintf("1\n0\n%d\n", len(layer.data)))
			hdr.Size = int64(len(data))
			// tar.Writer refuses GNU.sparse keys, so they are renamed below.
			hdr.PAXRecords = map[string]string{
				"GNU-sparse.major": "1", "GNU-sparse.minor": "0",
				"GNU-sparse.name": layer.name, "GNU-sparse.realsize": strconv.Itoa(len(layer.data)),
			}
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "image.tar")
	if err := os.WriteFile(path, bytes.ReplaceAll(buf.Bytes(), []byte("GNU-sparse"), []byte("GNU.sparse")), 0o600); err != nil {
		t.Fatal(err)
	}
	host, writes := testRegistry(t, nil)
	if _, err := Archive(t.Context(), path, host+"/app:1", "", nil); err == nil || !strings.Contains(err.Error(), "extended tar header") {
		t.Errorf("err = %v, want the sparse entry refused", err)
	}
	if len(*writes) > 0 {
		t.Errorf("sent %v before refusing", *writes)
	}
}

func TestArchive_RefusesOtherEntryTypes(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: "manifest.json", Linkname: "other.json"}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "image.tar")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openArchive(path); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("err = %v, want the symlink refused", err)
	}
}

func TestArchive_FailureLeavesTheTag(t *testing.T) {
	host, writes := testRegistry(t, func(r *http.Request) bool {
		return r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/manifests/sha256:")
	})
	if _, err := Archive(t.Context(), writeArchive(t, testArchive()), host+"/app:1", "", nil); err == nil {
		t.Fatal("want the registry's refusal")
	}
	for _, w := range *writes {
		if strings.HasSuffix(w, "/manifests/1") {
			t.Error("the tag was written although an image manifest was refused")
		}
	}
}

func TestArchive_BadInput(t *testing.T) {
	text := filepath.Join(t.TempDir(), "image.tar")
	if err := os.WriteFile(text, []byte(strings.Repeat("not a tarball ", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, in := range [][2]string{{text, "r.example/app:1"}, {"does-not-exist.tar", "r.example/app:1"}, {writeArchive(t, testArchive()), "r.example/App:1"}, {writeArchive(t, testArchive()), ""}} {
		if _, err := Archive(t.Context(), in[0], in[1], "", nil); err == nil {
			t.Errorf("%v: want an error", in)
		}
	}
}

func TestArchive_WantedDigest(t *testing.T) {
	host, writes := testRegistry(t, nil)
	t.Setenv("NIMBOPACKS_SOURCE_TOKEN", "secret")
	files := testArchive()
	path := writeArchive(t, files)
	if _, err := Archive(t.Context(), path, host+"/app:1", "sha256:"+strings.Repeat("0", 64), nil); err == nil || len(*writes) > 0 {
		t.Errorf("another digest must be refused before anything is sent: err = %v, sent %v", err, *writes)
	}
	if _, err := Archive(t.Context(), path, host+"/app:1", sum(files[len(files)-1].data).String(), nil); err != nil {
		t.Error(err)
	}
	if _, ok := os.LookupEnv("NIMBOPACKS_SOURCE_TOKEN"); ok {
		t.Error("credential helpers would inherit the source token")
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEncryptedLogin(t *testing.T) {
	tests := []struct {
		url   string
		login bool
		sent  bool
	}{
		{"https://10.0.0.5:5000/v2/", true, true},
		{"http://10.0.0.5:5000/v2/", true, false},
		{"http://registry.local/v2/", true, false},
		{"http://10.0.0.5:5000/v2/", false, true},
		{"http://127.0.0.1:5000/v2/", true, true},
		{"http://[::1]:5000/v2/", true, true},
		{"http://localhost:5000/v2/", true, true},
		{"http://localhost.example/v2/", true, false},
	}
	for _, tt := range tests {
		sent := false
		next := roundTripper(func(*http.Request) (*http.Response, error) {
			sent = true
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tt.url, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if tt.login {
			req.SetBasicAuth("user", "secret")
		}
		res, err := encryptedLogin{next}.RoundTrip(req)
		if err == nil {
			res.Body.Close()
		}
		if sent != tt.sent || (err == nil) != tt.sent {
			t.Errorf("%s, login %v: sent = %v, err = %v", tt.url, tt.login, sent, err)
		}
	}
}
