package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/open-policy-agent/opa/internal/file/archive"

	"github.com/open-policy-agent/opa/v1/loader/filter"
	"github.com/open-policy-agent/opa/v1/util/test"
)

const testReadLimit = (1024 * 1024) + 1

var archiveFiles = map[string]string{
	"/a.json":                          "a",
	"/a/b.json":                        "b",
	"/a/b/c.json":                      "c",
	"/a/b/d/data.json":                 "hello",
	"/a/c/data.yaml":                   "12",
	"/some.txt":                        "text",
	"/policy.rego":                     "package foo\n p = 1",
	"/roles/policy.rego":               "package bar\n p = 1",
	"/deeper/dir/path/than/others/foo": "bar",
}

func TestTarballLoader(t *testing.T) {

	files := map[string]string{
		"/archive.tar.gz": "",
	}

	test.WithTempFS(files, func(rootDir string) {
		tarballFile := filepath.Join(rootDir, "archive.tar.gz")
		f := testGetTarballFile(t, rootDir)

		loader := NewTarballLoaderWithBaseURL(f, tarballFile)

		defer f.Close()

		testLoader(t, loader, tarballFile, archiveFiles)
	})
}

func TestIterator(t *testing.T) {

	files := make([][2]string, 0, len(archiveFiles))
	for name, content := range archiveFiles {
		files = append(files, [2]string{name, content})
	}

	buf := archive.MustWriteTarGz(files)
	bundle, err := NewReader(buf).WithLazyLoadingMode(true).Read()
	if err != nil {
		t.Fatal(err)
	}

	iterator := NewIterator(bundle.Raw)
	fileCount := 0
	for {
		_, err := iterator.Next()
		if err != nil && err != io.EOF {
			t.Fatalf("Unexpected error: %s", err)
		} else if err == io.EOF {
			break
		}
		fileCount++
	}

	expCount := 4
	if fileCount != expCount {
		t.Fatalf("Expected to read %d files, read %d", expCount, fileCount)
	}
}

func TestIteratorOrder(t *testing.T) {

	var archFiles = map[string]string{
		"/a/b/c/data.json":     "[1,2,3]",
		"/a/b/d/e/data.json":   `e: true`,
		"/data.json":           `{"x": {"y": true}, "a": {"b": {"z": true}}}`,
		"/a/b/y/x/z/data.yaml": `foo: 1`,
		"/a/b/data.json":       "[4,5,6]",
		"/a/data.json":         "hello",
		"/policy.rego":         "package foo\n p = 1",
		"/roles/policy.rego":   "package bar\n p = 1",
	}

	files := make([][2]string, 0, len(archFiles))
	for name, content := range archFiles {
		files = append(files, [2]string{name, content})
	}

	buf := archive.MustWriteTarGz(files)
	bundle, err := NewReader(buf).WithLazyLoadingMode(true).Read()
	if err != nil {
		t.Fatal(err)
	}

	iterator := NewIterator(bundle.Raw)

	fileCount := 0
	actualDataFiles := []string{}

	for {
		i, err := iterator.Next()
		if err != nil && err != io.EOF {
			t.Fatalf("Unexpected error: %s", err)
		} else if err == io.EOF {
			break
		}
		fileCount++

		if !strings.HasSuffix(i.Path.String(), RegoExt) {
			actualDataFiles = append(actualDataFiles, i.Path.String())
		}
	}

	expCount := 8
	if fileCount != expCount {
		t.Fatalf("Expected to read %d files, read %d", expCount, fileCount)
	}

	expDataFiles := []string{"/", "/a", "/a/b", "/a/b/c", "/a/b/d/e", "/a/b/y/x/z"}

	if !slices.Equal(expDataFiles, actualDataFiles) {
		t.Fatalf("Expected data files %v but got %v", expDataFiles, actualDataFiles)
	}
}

func TestDirectoryLoader(t *testing.T) {
	test.WithTempFS(archiveFiles, func(rootDir string) {
		loader := NewDirectoryLoader(rootDir)

		testLoader(t, loader, rootDir, archiveFiles)
	})
}

func TestTarballLoaderWithMaxSizeBytesLimit(t *testing.T) {
	rootDir := t.TempDir()
	tarballFile := filepath.Join(rootDir, "archive.tar.gz")

	f := testGetTarballFile(t, rootDir)

	loader := NewTarballLoaderWithBaseURL(f, tarballFile).WithSizeLimitBytes(5)

	defer f.Close()

	_, err := loader.NextFile()
	if err == nil {
		t.Fatal("Expected error but got nil")
	}

	// Order of iteration over files in the tarball aren't necessarily in a deterministic order,
	// but luckily we have 2 files of 18 bytes. Just skip checking for the name here.
	expected := "size (18 bytes) exceeds configured size_limit_bytes (5 bytes)"

	if !strings.Contains(err.Error(), expected) {
		t.Errorf("Expected %q but got %v", expected, err)
	}
}
func TestTarballLoaderWithFilter(t *testing.T) {

	files := map[string]string{
		"/a/data.json":            `{"foo": "not-bar"}`,
		"/policy.rego":            "package foo\n p = 1",
		"/policy_test.rego":       "package foo\n test_p { p }",
		"/a/b/c/policy.rego":      "package bar\n q = 1",
		"/a/b/c/policy_test.rego": "package bar\n test_q { q }",
		"/.manifest":              `{"roots": ["a", "foo"]}`,
	}

	expectedFiles := map[string]string{
		"/a/data.json":       `{"foo": "not-bar"}`,
		"/policy.rego":       "package foo\n p = 1",
		"/a/b/c/policy.rego": "package bar\n q = 1",
		"/.manifest":         `{"roots": ["a", "foo"]}`,
	}

	gzFileIn := map[string]string{
		"/archive.tar.gz": "",
	}

	test.WithTempFS(gzFileIn, func(rootDir string) {
		tarballFile := filepath.Join(rootDir, "archive.tar.gz")
		f, err := os.Create(tarballFile)
		if err != nil {
			t.Fatalf("Unexpected error: %s", err)
		}

		gzFiles := make([][2]string, 0, len(files))
		for name, content := range files {
			gzFiles = append(gzFiles, [2]string{name, content})
		}

		_, err = f.Write(archive.MustWriteTarGz(gzFiles).Bytes())
		if err != nil {
			t.Fatalf("Unexpected error: %s", err)
		}
		f.Close()

		f, err = os.Open(tarballFile)
		if err != nil {
			t.Fatalf("Unexpected error: %s", err)
		}

		loader := NewTarballLoaderWithBaseURL(f, tarballFile).WithFilter(func(abspath string, info os.FileInfo, depth int) bool {
			return getFilter("*_test.rego")(abspath, info, depth)
		})

		defer f.Close()

		testLoader(t, loader, tarballFile, expectedFiles)
	})
}

func TestTarballLoaderWithFilterDir(t *testing.T) {

	files := map[string]string{
		"/a/data.json":            `{"foo": "not-bar"}`,
		"/policy.rego":            "package foo\n p = 1",
		"/policy_test.rego":       "package foo\n test_p { p }",
		"/a/b/c/policy.rego":      "package bar\n q = 1",
		"/a/b/c/policy_test.rego": "package bar\n test_q { q }",
		"/a/.manifest":            `{"roots": ["a", "foo"]}`,
		"/ab/policy.rego":         "package ab\n r = 1",
	}

	expectedFiles := map[string]string{
		"/policy.rego":    "package foo\n p = 1",
		"/ab/policy.rego": "package ab\n r = 1",
	}

	gzFileIn := map[string]string{
		"/archive.tar.gz": "",
	}

	test.WithTempFS(gzFileIn, func(rootDir string) {
		tarballFile := filepath.Join(rootDir, "archive.tar.gz")
		f, err := os.Create(tarballFile)
		if err != nil {
			t.Fatalf("Unexpected error: %s", err)
		}

		gzFiles := make([][2]string, 0, len(files))
		for name, content := range files {
			gzFiles = append(gzFiles, [2]string{name, content})
		}

		_, err = f.Write(archive.MustWriteTarGz(gzFiles).Bytes())
		if err != nil {
			t.Fatalf("Unexpected error: %s", err)
		}
		f.Close()

		f, err = os.Open(tarballFile)
		if err != nil {
			t.Fatalf("Unexpected error: %s", err)
		}

		loader := NewTarballLoaderWithBaseURL(f, tarballFile).WithFilter(func(abspath string, info os.FileInfo, depth int) bool {
			return getFilter("*_test.rego")(abspath, info, depth) || getFilter("a")(abspath, info, depth)
		})

		defer f.Close()

		fileCount := 0
		for {
			f, err := loader.NextFile()
			if err != nil && err != io.EOF {
				t.Fatalf("Unexpected error: %s", err)
			} else if err == io.EOF {
				break
			}

			expPath := strings.TrimPrefix(f.URL(), tarballFile)
			if f.Path() != expPath {
				t.Fatalf("Expected path to be %v but got %v", expPath, f.Path())
			}

			_, found := expectedFiles[f.Path()]
			if !found {
				t.Fatalf("Found unexpected file %s", f.Path())
			}

			fileCount++
		}

		if fileCount != len(expectedFiles) {
			t.Fatalf("Expected to read %d files, read %d", len(expectedFiles), fileCount)
		}
	})
}

func TestTarballLoaderWithFilterDirEntries(t *testing.T) {
	type tarEntry struct {
		name    string
		isDir   bool
		content string
	}

	cases := []struct {
		name     string
		ignore   string
		entries  []tarEntry
		expected []string
	}{
		{
			name:   "dot-slash prefixed hidden directory skipped with ignore dot-star",
			ignore: ".*",
			entries: []tarEntry{
				{name: "./", isDir: true},
				{name: "./.hidden/", isDir: true},
				{name: "./.hidden/policy.rego", content: "package hidden\np = 1"},
				{name: "./.hidden/sub/", isDir: true},
				{name: "./.hidden/sub/nested.rego", content: "package nested\nq = 1"},
				{name: "./visible/", isDir: true},
				{name: "./visible/policy.rego", content: "package visible\nr = 1"},
				{name: "./policy.rego", content: "package root\ns = 1"},
			},
			expected: []string{"./policy.rego", "./visible/policy.rego"},
		},
		{
			name:   "forward-slash nested path skipped without affecting sibling prefix",
			ignore: "a",
			entries: []tarEntry{
				{name: "a/", isDir: true},
				{name: "a/b/", isDir: true},
				{name: "a/b/c.rego", content: "package abc\np = 1"},
				{name: "a/policy.rego", content: "package a\nq = 1"},
				{name: "ab/", isDir: true},
				{name: "ab/policy.rego", content: "package ab\nr = 1"},
				{name: "policy.rego", content: "package root\ns = 1"},
			},
			expected: []string{"ab/policy.rego", "policy.rego"},
		},
		{
			name:   "dot-slash prefixed hidden directory without an entry skipped with ignore dot-star",
			ignore: ".*",
			entries: []tarEntry{
				{name: "./", isDir: true},
				{name: "./policy.rego", content: "package root\ns = 1"},
				{name: "./.github/policy.rego", content: "package github\np = 1"},
			},
			expected: []string{"./policy.rego"},
		},
		{
			name:   "directories without entries skipped",
			ignore: "vendor",
			entries: []tarEntry{
				{name: "/vendor/policy.rego", content: "package vendor\np = 1"},
				{name: "/vendor/sub/policy.rego", content: "package sub\nq = 1"},
				{name: "/policy.rego", content: "package root\ns = 1"},
			},
			expected: []string{"/policy.rego"},
		},
		{
			name:   "file listed before its directory entry skipped",
			ignore: "a",
			entries: []tarEntry{
				{name: "a/b.rego", content: "package b\np = 1"},
				{name: "a/", isDir: true},
				{name: "a/c.rego", content: "package c\nq = 1"},
				{name: "policy.rego", content: "package root\ns = 1"},
			},
			expected: []string{"policy.rego"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			gw := gzip.NewWriter(&buf)
			tw := tar.NewWriter(gw)
			for _, e := range tc.entries {
				hdr := &tar.Header{Name: e.name, Mode: 0o644}
				if e.isDir {
					hdr.Typeflag = tar.TypeDir
					hdr.Mode = 0o755
				} else {
					hdr.Typeflag = tar.TypeReg
					hdr.Size = int64(len(e.content))
				}
				if err := tw.WriteHeader(hdr); err != nil {
					t.Fatalf("WriteHeader(%q): %v", e.name, err)
				}
				if !e.isDir {
					if _, err := tw.Write([]byte(e.content)); err != nil {
						t.Fatalf("Write(%q): %v", e.name, err)
					}
				}
			}
			if err := tw.Close(); err != nil {
				t.Fatalf("tar Close: %v", err)
			}
			if err := gw.Close(); err != nil {
				t.Fatalf("gzip Close: %v", err)
			}

			loader := NewTarballLoaderWithBaseURL(&buf, "").WithFilter(getFilter(tc.ignore))

			var got []string
			for {
				f, err := loader.NextFile()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatalf("NextFile: %v", err)
				}
				got = append(got, f.Path())
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.expected) {
				t.Fatalf("expected files %v, got %v", tc.expected, got)
			}
		})
	}
}

func TestDirectoryLoaderWithFilter(t *testing.T) {
	files := map[string]string{
		"/a/data.json":            `{"foo": "not-bar"}`,
		"/policy.rego":            "package foo\n p = 1",
		"/policy_test.rego":       "package foo\n test_p { p }",
		"/a/b/c/policy.rego":      "package bar\n q = 1",
		"/a/b/c/policy_test.rego": "package bar\n test_q { q }",
		"/.manifest":              `{"roots": ["a", "foo"]}`,
	}

	expectedFiles := map[string]struct{}{
		"/a/data.json":       {},
		"/policy.rego":       {},
		"/a/b/c/policy.rego": {},
		"/.manifest":         {},
	}

	test.WithTempFS(files, func(rootDir string) {

		dl := NewDirectoryLoader(rootDir).WithFilter(func(abspath string, info os.FileInfo, depth int) bool {
			return getFilter("*_test.rego")(abspath, info, depth)
		})

		fileCount := 0
		for {
			f, err := dl.NextFile()
			if err != nil && err != io.EOF {
				t.Fatalf("Unexpected error: %s", err)
			} else if err == io.EOF {
				break
			}

			expPath := strings.TrimPrefix(f.URL(), rootDir)
			if f.Path() != expPath {
				t.Fatalf("Expected path to be %v but got %v", expPath, f.Path())
			}

			_, found := expectedFiles[f.Path()]
			if !found {
				t.Fatalf("Found unexpected file %s", f.Path())
			}

			fileCount++
		}

		if fileCount != len(expectedFiles) {
			t.Fatalf("Expected to read %d files, read %d", len(expectedFiles), fileCount)
		}
	})
}

func TestDirectoryLoaderWithFilterDir(t *testing.T) {
	files := map[string]string{
		"/a/data.json":            `{"foo": "not-bar"}`,
		"/policy.rego":            "package foo\n p = 1",
		"/policy_test.rego":       "package foo\n test_p { p }",
		"/a/b/c/policy.rego":      "package bar\n q = 1",
		"/a/b/c/policy_test.rego": "package bar\n test_q { q }",
		"/a/.manifest":            `{"roots": ["a", "foo"]}`,
	}

	expectedFiles := map[string]struct{}{
		"/policy.rego":      {},
		"/policy_test.rego": {},
	}

	test.WithTempFS(files, func(rootDir string) {

		dl := NewDirectoryLoader(rootDir).WithFilter(func(abspath string, info os.FileInfo, depth int) bool {
			return getFilter("a")(abspath, info, depth)
		})

		fileCount := 0
		for {
			f, err := dl.NextFile()
			if err != nil && err != io.EOF {
				t.Fatalf("Unexpected error: %s", err)
			} else if err == io.EOF {
				break
			}

			expPath := strings.TrimPrefix(f.URL(), rootDir)
			if f.Path() != expPath {
				t.Fatalf("Expected path to be %v but got %v", expPath, f.Path())
			}

			_, found := expectedFiles[f.Path()]
			if !found {
				t.Fatalf("Found unexpected file %s", f.Path())
			}

			fileCount++
		}

		if fileCount != len(expectedFiles) {
			t.Fatalf("Expected to read %d files, read %d", len(expectedFiles), fileCount)
		}
	})

}

func TestDirectoryLoaderWithFilterMatchingRoot(t *testing.T) {
	files := map[string]string{
		"/.bundle/policy.rego":         "package foo\n p = 1",
		"/.bundle/.hidden/policy.rego": "package hidden\n q = 1",
		"/.bundle/sub/policy.rego":     "package sub\n r = 1",
	}

	expectedFiles := map[string]string{
		"/policy.rego":     "package foo\n p = 1",
		"/sub/policy.rego": "package sub\n r = 1",
	}

	test.WithTempFS(files, func(rootDir string) {
		root := filepath.Join(rootDir, ".bundle")
		testLoader(t, NewDirectoryLoader(root).WithFilter(getFilter(".*")), root, expectedFiles)
	})
}

func TestGetDepth(t *testing.T) {
	cases := []struct {
		path  string
		isDir bool
		want  int
	}{
		{path: "policy.rego", want: 1},
		{path: "/policy.rego", want: 1},
		{path: "a/b/c.rego", want: 2},
		{path: "./a/b/c.rego", want: 2},
		{path: filepath.Join("a", "b", "c.rego"), want: 2},
		{path: "b/", isDir: true, want: 1},
		{path: "./b/", isDir: true, want: 1},
		{path: "/a/b/", isDir: true, want: 2},
		{path: filepath.Join("a", "b"), isDir: true, want: 2},
	}

	for _, tc := range cases {
		if got := getdepth(tc.path, tc.isDir); got != tc.want {
			t.Errorf("getdepth(%q, %t) = %d, want %d", tc.path, tc.isDir, got, tc.want)
		}
	}
}

func testGetTarballFile(t *testing.T, root string) *os.File {
	t.Helper()

	tarballFile := filepath.Join(root, "archive.tar.gz")
	f, err := os.Create(tarballFile)
	if err != nil {
		t.Fatalf("Unexpected error: %s", err)
	}

	gzFiles := make([][2]string, 0, len(archiveFiles))
	for name, content := range archiveFiles {
		gzFiles = append(gzFiles, [2]string{name, content})
	}

	_, err = f.Write(archive.MustWriteTarGz(gzFiles).Bytes())
	if err != nil {
		t.Fatalf("Unexpected error: %s", err)
	}
	f.Close()

	f, err = os.Open(tarballFile)
	if err != nil {
		t.Fatalf("Unexpected error: %s", err)
	}

	return f
}

func testLoader(t *testing.T, loader DirectoryLoader, baseURL string, expectedFiles map[string]string) {
	t.Helper()

	fileCount := 0
	for {
		f, err := loader.NextFile()
		if err != nil && err != io.EOF {
			t.Fatalf("Unexpected error: %s", err)
		} else if err == io.EOF {
			break
		}

		expPath := strings.TrimPrefix(f.URL(), baseURL)
		if f.Path() != expPath {
			t.Fatalf("Expected path to be %v but got %v", expPath, f.Path())
		}

		var buf bytes.Buffer
		n, err := f.Read(&buf, testReadLimit)
		f.Close() // always close, even on error
		if err != nil && err != io.EOF {
			t.Fatalf("Unexpected error: %s", err)
		} else if err == nil && n >= testReadLimit {
			t.Fatal("Attempted to read too much data")
		}

		expectedContent, found := expectedFiles[f.Path()]
		if !found {
			t.Fatalf("Found unexpected file %s", f.Path())
		}
		if expectedContent != buf.String() {
			t.Fatalf("Content mismatch for file %s\n\nExpected:\n%s\n\nActual:\n%s\n\n",
				f.Path(), expectedContent, buf.String())
		}

		fileCount++
	}

	if fileCount != len(expectedFiles) {
		t.Fatalf("Expected to read %d files, read %d", len(expectedFiles), fileCount)
	}
}

func TestNewDirectoryLoaderNormalizedRoot(t *testing.T) {
	cases := []struct {
		note     string
		root     string
		expected string
	}{
		{
			note:     "abs",
			root:     "/a/b/c",
			expected: "/a/b/c",
		},
		{
			note:     "trailing slash",
			root:     "/a/b/c/",
			expected: "/a/b/c",
		},
		{
			note:     "double slash",
			root:     "/a//b",
			expected: "/a/b",
		},
		{
			note:     "inner dot dot",
			root:     "a/../a/b",
			expected: "a/b",
		},
		{
			note:     "empty",
			root:     "",
			expected: "",
		},
		{
			note:     "single abs",
			root:     "/",
			expected: "/",
		},
		{
			note:     "single relative",
			root:     "foo",
			expected: "foo",
		},
		{
			note:     "single relative dot",
			root:     ".",
			expected: ".",
		},
		{
			note:     "single relative dot slash",
			root:     "./",
			expected: ".",
		},
		{
			note:     "relative leading dot slash",
			root:     "./a/b/c",
			expected: "a/b/c",
		},
		{
			note:     "relative",
			root:     "a/b/c",
			expected: "a/b/c",
		},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			l := NewDirectoryLoader(tc.root)
			actual := l.(*dirLoader).root
			if actual != tc.expected {
				t.Fatalf("Expected root %s got %s", tc.expected, actual)
			}
		})
	}
}

func getFilter(pattern string) filter.LoaderFilter {
	return func(_ string, info os.FileInfo, depth int) bool {
		match, _ := filepath.Match(pattern, info.Name())
		return match && depth >= 1
	}
}

func TestFormatPathChrootedManifests(t *testing.T) {
	sep := string(filepath.Separator)
	cases := []struct {
		note     string
		fileName string
		root     string
		want     string
	}{
		{
			note:     "json manifest at chroot .",
			fileName: ".manifest",
			root:     ".",
			want:     sep + ".manifest",
		},
		{
			note:     "proto manifest at chroot .",
			fileName: ".manifest.pb",
			root:     ".",
			want:     sep + ".manifest.pb",
		},
		{
			note:     "signatures file at chroot .",
			fileName: ".signatures.json",
			root:     ".",
			want:     sep + ".signatures.json",
		},
		{
			note:     "json manifest at named chroot",
			fileName: filepath.Join("a", "b", ".manifest"),
			root:     filepath.Join("a", "b"),
			want:     sep + ".manifest",
		},
		{
			note:     "proto manifest at named chroot",
			fileName: filepath.Join("a", "b", ".manifest.pb"),
			root:     filepath.Join("a", "b"),
			want:     sep + ".manifest.pb",
		},
	}

	for _, tc := range cases {
		t.Run(tc.note, func(t *testing.T) {
			got := formatPath(tc.fileName, tc.root, Chrooted)
			if got != tc.want {
				t.Fatalf("formatPath(%q, %q, Chrooted) = %q, want %q", tc.fileName, tc.root, got, tc.want)
			}
		})
	}
}

// collectLoaderFiles drains the loader and returns descriptors keyed by Path().
func collectLoaderFiles(l DirectoryLoader) (map[string]*Descriptor, error) {
	out := map[string]*Descriptor{}
	for {
		f, err := l.NextFile()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		out[f.Path()] = f
	}
}

func TestLoadersRootAtManifestDir(t *testing.T) {
	const multiDirErr = "bundle contains manifest files in multiple directories"

	rooted := map[string]string{
		"dir/sub/.manifest": `{}`,
		"dir/sub/x.rego":    "package x",
		"dir/sub/n/y.rego":  "package n",
		"dir/top.rego":      "package top",
	}

	tests := []struct {
		note  string
		files map[string]string
		roots []string
		err   string
	}{
		{
			note:  "rooted at manifest dir, unclean roots",
			files: rooted,
			roots: []string{"dir", "dir//sub", "dir/sub/", "dir/../dir/sub"},
		},
		{
			note:  "manifests in multiple dirs",
			files: map[string]string{"dir/a/.manifest": `{}`, "dir/b/.manifest": `{}`},
			roots: []string{"dir"},
			err:   multiDirErr,
		},
	}

	sep := string(filepath.Separator)
	type mkLoader func(t *testing.T, files map[string]string, root string, run func(DirectoryLoader, string))
	loaders := map[string]mkLoader{
		"directory": func(t *testing.T, files map[string]string, root string, run func(DirectoryLoader, string)) {
			tmp := map[string]string{}
			for k, v := range files {
				tmp["/"+k] = v
			}
			test.WithTempFS(tmp, func(dir string) {
				run(NewDirectoryLoader(dir+sep+filepath.FromSlash(root)), filepath.Join(dir, "dir", "sub"))
			})
		},
		"fs": func(t *testing.T, files map[string]string, root string, run func(DirectoryLoader, string)) {
			fsys := fstest.MapFS{}
			for k, v := range files {
				fsys[k] = &fstest.MapFile{Data: []byte(v)}
			}
			// The fs loader's URLs are chrooted paths.
			run(NewFSLoaderWithRoot(fsys, root), "")
		},
	}

	for _, tc := range tests {
		for name, mk := range loaders {
			for _, root := range tc.roots {
				t.Run(tc.note+"/"+name+"/"+root, func(t *testing.T) {
					mk(t, tc.files, root, func(l DirectoryLoader, urlBase string) {
						got, err := collectLoaderFiles(l)
						if tc.err != "" {
							if err == nil || !strings.Contains(err.Error(), tc.err) {
								t.Fatalf("expected %q, got %v", tc.err, err)
							}
							return
						}
						if err != nil {
							t.Fatal(err)
						}
						exp := []string{"/.manifest", "/n/y.rego", "/x.rego"}
						if paths := slices.Sorted(maps.Keys(got)); !slices.Equal(paths, exp) {
							t.Fatalf("expected %v, got %v", exp, paths)
						}
						expURL := "/x.rego"
						if urlBase != "" {
							expURL = filepath.Join(urlBase, "x.rego")
						}
						if got["/x.rego"].URL() != expURL {
							t.Fatalf("expected URL %q, got %q", expURL, got["/x.rego"].URL())
						}
					})
				})
			}
		}
	}
}

// offsetForwarder wraps a loader and forwards RootOffset.
type offsetForwarder struct {
	DirectoryLoader
}

func (o offsetForwarder) RootOffset() string {
	return o.DirectoryLoader.(rootOffsetter).RootOffset()
}

func TestWrappedLoaderRootOffset(t *testing.T) {
	test.WithTempFS(map[string]string{
		"/sub/.manifest": `{}`,
		"/sub/x.rego":    "package x",
	}, func(root string) {
		l := offsetForwarder{NewDirectoryLoader(root)}
		b, err := NewCustomReader(l).WithBaseDir("/base").Read()
		if err != nil {
			t.Fatal(err)
		}
		if len(b.Modules) != 1 || filepath.ToSlash(b.Modules[0].Path) != "/base/sub/x.rego" {
			t.Fatalf("expected module path /base/sub/x.rego, got %+v", b.Modules)
		}
		if b.Modules[0].RelativePath != "/x.rego" {
			t.Errorf("expected RelativePath /x.rego, got %q", b.Modules[0].RelativePath)
		}
	})
}
