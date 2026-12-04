package bundle

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/open-policy-agent/opa/v1/loader/filter"
	"github.com/open-policy-agent/opa/v1/util"

	"github.com/open-policy-agent/opa/v1/storage"
)

const maxSizeLimitBytesErrMsg = "bundle file %s size (%d bytes) exceeds configured size_limit_bytes (%d bytes)"

// Descriptor contains information about a file and
// can be used to read the file contents.
type Descriptor struct {
	url       string
	path      string
	reader    io.Reader
	closer    io.Closer
	closeOnce *sync.Once
}

// lazyFile defers reading the file until the first call of Read
type lazyFile struct {
	path string
	file *os.File
}

// newLazyFile creates a new instance of lazyFile
func newLazyFile(path string) *lazyFile {
	return &lazyFile{path: path}
}

// Read implements io.Reader. It will check if the file has been opened
// and open it if it has not before attempting to read using the file's
// read method
func (f *lazyFile) Read(b []byte) (int, error) {
	var err error

	if f.file == nil {
		if f.file, err = os.Open(f.path); err != nil {
			return 0, fmt.Errorf("failed to open file %s: %w", f.path, err)
		}
	}

	return f.file.Read(b)
}

// Close closes the lazy file if it has been opened using the file's
// close method
func (f *lazyFile) Close() error {
	if f.file != nil {
		return f.file.Close()
	}

	return nil
}

func NewDescriptor(url, path string, reader io.Reader) *Descriptor {
	return &Descriptor{
		url:    url,
		path:   path,
		reader: reader,
	}
}

func (d *Descriptor) WithCloser(closer io.Closer) *Descriptor {
	d.closer = closer
	d.closeOnce = new(sync.Once)
	return d
}

// Path returns the path of the file.
func (d *Descriptor) Path() string {
	return d.path
}

// URL returns the url of the file.
func (d *Descriptor) URL() string {
	return d.url
}

// Read will read all the contents from the file the Descriptor refers to
// into the dest writer up n bytes. Will return an io.EOF error
// if EOF is encountered before n bytes are read.
func (d *Descriptor) Read(dest io.Writer, n int64) (int64, error) {
	n, err := io.CopyN(dest, d.reader, n)
	return n, err
}

// Close the file, on some Loader implementations this might be a no-op.
// It should *always* be called regardless of file.
func (d *Descriptor) Close() error {
	var err error
	if d.closer != nil {
		d.closeOnce.Do(func() {
			err = d.closer.Close()
		})
	}
	return err
}

// PathFormat controls how a loader formats Descriptor paths. The Reader
// expects paths relative to the bundle root, so `.manifest`,
// `.signatures.json`, and `patch.json` must have paths like "/.manifest".
// Directory loaders produce these with Chrooted (the default). With
// SlashRooted or Passthrough their paths include the loader's root
// directory, and the Reader rejects those metadata files.
type PathFormat int64

const (
	Chrooted PathFormat = iota
	SlashRooted
	Passthrough
)

// DirectoryLoader defines an interface which can be used to load
// files from a directory by iterating over each one in the tree.
type DirectoryLoader interface {
	// NextFile must return io.EOF if there is no next value. The returned
	// descriptor should *always* be closed when no longer needed.
	NextFile() (*Descriptor, error)
	// WithFilter skips the files and directories, other than the loader's
	// root, for which filter returns true.
	WithFilter(filter filter.LoaderFilter) DirectoryLoader
	WithPathFormat(PathFormat) DirectoryLoader
	WithSizeLimitBytes(sizeLimitBytes int64) DirectoryLoader
	WithFollowSymlinks(followSymlinks bool) DirectoryLoader
}

type dirLoader struct {
	root              string
	walkRoot          string
	offset            string
	files             []string
	idx               int
	filter            filter.LoaderFilter
	pathFormat        PathFormat
	maxSizeLimitBytes int64
	followSymlinks    bool
}

// NewDirectoryLoader returns a basic DirectoryLoader implementation
// that will load files from a given root directory path.
func NewDirectoryLoader(root string) DirectoryLoader {
	// Walk the root as given, as a trailing separator makes filepath.Walk
	// follow a symlinked root. Walked child paths are cleaned regardless.
	d := dirLoader{
		root:       cleanRoot(root, filepath.Clean),
		walkRoot:   root,
		pathFormat: Chrooted,
	}
	return &d
}

// WithFilter specifies the filter object to use to filter files while loading bundles
func (d *dirLoader) WithFilter(filter filter.LoaderFilter) DirectoryLoader {
	d.filter = filter
	return d
}

// WithPathFormat specifies how a path is formatted in a Descriptor
func (d *dirLoader) WithPathFormat(pathFormat PathFormat) DirectoryLoader {
	d.pathFormat = pathFormat
	return d
}

// WithSizeLimitBytes specifies the maximum size of any file in the directory to read
func (d *dirLoader) WithSizeLimitBytes(sizeLimitBytes int64) DirectoryLoader {
	d.maxSizeLimitBytes = sizeLimitBytes
	return d
}

// WithFollowSymlinks specifies whether to follow symlinks when loading files from the directory
func (d *dirLoader) WithFollowSymlinks(followSymlinks bool) DirectoryLoader {
	d.followSymlinks = followSymlinks
	return d
}

// cleanRoot cleans a loader root so it matches the cleaned paths that walks
// yield (ex "./src//bundle/" -> "src/bundle"). Empty roots are left alone.
func cleanRoot(root string, clean func(string) string) string {
	if root == "" {
		return root
	}
	return clean(root)
}

func formatPath(fileName string, root string, pathFormat PathFormat) string {
	return formatPathSep(fileName, root, filepath.FromSlash(root), pathFormat, string(filepath.Separator))
}

// formatFSPath is formatPath for fs.FS paths, which are always
// slash-separated, so descriptor paths are the same on every OS.
func formatFSPath(fileName string, root string, pathFormat PathFormat) string {
	return formatPathSep(fileName, root, root, pathFormat, "/")
}

// formatPathSep formats fileName per pathFormat using sep as the separator.
// trimRoot is root in the separator's form.
func formatPathSep(fileName, root, trimRoot string, pathFormat PathFormat, sep string) string {
	switch pathFormat {
	case SlashRooted:
		return util.WithPrefix(fileName, sep)
	case Chrooted:
		// Trim off the root directory and return path as if chrooted. Walked
		// paths have no "./" prefix at root ".", so trimming there would strip
		// the dot from dotfiles like ".signatures.json".
		if root != "." {
			fileName = strings.TrimPrefix(fileName, trimRoot)
		}
		return util.WithPrefix(fileName, sep)
	case Passthrough:
		fallthrough
	default:
		return fileName
	}
}

// NextFile iterates to the next file in the directory tree
// and returns a file Descriptor for the file.
func (d *dirLoader) NextFile() (*Descriptor, error) {
	// build a list of all files we will iterate over and read, but only one time
	if d.files == nil {
		d.files = []string{}
		err := filepath.Walk(d.walkRoot, func(path string, info os.FileInfo, _ error) error {
			if info == nil {
				return nil
			}

			if info.Mode().IsRegular() || (d.followSymlinks && info.Mode().Type()&fs.ModeSymlink == fs.ModeSymlink) {
				if d.filter != nil && d.filter(filepath.ToSlash(path), info, getdepth(path, false)) {
					return nil
				}
				if d.maxSizeLimitBytes > 0 && info.Size() > d.maxSizeLimitBytes {
					return fmt.Errorf(maxSizeLimitBytesErrMsg, strings.TrimPrefix(path, "/"), info.Size(), d.maxSizeLimitBytes)
				}
				d.files = append(d.files, path)
			} else if info.Mode().IsDir() {
				if d.filter != nil && path != d.walkRoot && d.filter(filepath.ToSlash(path), info, getdepth(path, true)) {
					return filepath.SkipDir
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("failed to list files: %w", err)
		}
		if err := d.rootAtManifest(); err != nil {
			return nil, err
		}
	}

	// If done reading files then just return io.EOF
	// errors for each NextFile() call
	if d.idx >= len(d.files) {
		return nil, io.EOF
	}

	fileName := d.files[d.idx]
	d.idx++
	fh := newLazyFile(fileName)

	cleanedPath := formatPath(fileName, d.root, d.pathFormat)
	f := NewDescriptor(filepath.Join(d.root, cleanedPath), cleanedPath, fh).WithCloser(fh)
	return f, nil
}

type tarballLoader struct {
	baseURL           string
	r                 io.Reader
	tr                *tar.Reader
	files             []file
	idx               int
	filter            filter.LoaderFilter
	skipDir           map[string]bool
	pathFormat        PathFormat
	maxSizeLimitBytes int64
}

type file struct {
	name   string
	reader io.Reader
	path   storage.Path
	raw    []byte
}

// NewTarballLoader is deprecated. Use NewTarballLoaderWithBaseURL instead.
func NewTarballLoader(r io.Reader) DirectoryLoader {
	l := tarballLoader{
		r:          r,
		pathFormat: Passthrough,
	}
	return &l
}

// NewTarballLoaderWithBaseURL returns a new DirectoryLoader that reads
// files out of a gzipped tar archive. The file URLs will be prefixed
// with the baseURL.
func NewTarballLoaderWithBaseURL(r io.Reader, baseURL string) DirectoryLoader {
	l := tarballLoader{
		baseURL:    strings.TrimSuffix(baseURL, "/"),
		r:          r,
		pathFormat: Passthrough,
	}
	return &l
}

// WithFilter specifies the filter object to use to filter files while loading bundles
func (t *tarballLoader) WithFilter(filter filter.LoaderFilter) DirectoryLoader {
	t.filter = filter
	return t
}

// WithPathFormat specifies how a path is formatted in a Descriptor
func (t *tarballLoader) WithPathFormat(pathFormat PathFormat) DirectoryLoader {
	t.pathFormat = pathFormat
	return t
}

// WithSizeLimitBytes specifies the maximum size of any file in the tarball to read
func (t *tarballLoader) WithSizeLimitBytes(sizeLimitBytes int64) DirectoryLoader {
	t.maxSizeLimitBytes = sizeLimitBytes
	return t
}

// WithFollowSymlinks is a no-op for tarballLoader
func (t *tarballLoader) WithFollowSymlinks(_ bool) DirectoryLoader {
	return t
}

// NextFile iterates to the next file in the directory tree
// and returns a file Descriptor for the file.
func (t *tarballLoader) NextFile() (*Descriptor, error) {
	if t.tr == nil {
		gr, err := gzip.NewReader(t.r)
		if err != nil {
			return nil, fmt.Errorf("archive read failed: %w", err)
		}

		t.tr = tar.NewReader(gr)
	}

	if t.files == nil {
		t.files = []file{}

		if t.skipDir == nil {
			t.skipDir = map[string]bool{}
		}

		for {
			header, err := t.tr.Next()
			if err != nil {
				if err == io.EOF {
					break
				}
				return nil, err
			}

			// Keep iterating on the archive until we find a normal file
			if header.Typeflag == tar.TypeReg {

				if t.filter != nil {
					name := filepath.ToSlash(header.Name)
					if t.skippedDir(path.Dir(name), nil) || t.filter(name, header.FileInfo(), getdepth(header.Name, false)) {
						continue
					}
				}

				if t.maxSizeLimitBytes > 0 && header.Size > t.maxSizeLimitBytes {
					return nil, fmt.Errorf(maxSizeLimitBytesErrMsg, header.Name, header.Size, t.maxSizeLimitBytes)
				}

				f := file{name: header.Name}

				// Note(philipc): We rely on the previous size check in this loop for safety.
				buf := bytes.NewBuffer(make([]byte, 0, header.Size))
				if _, err := io.Copy(buf, t.tr); err != nil {
					return nil, fmt.Errorf("failed to copy file %s: %w", header.Name, err)
				}

				f.reader = buf

				t.files = append(t.files, f)
			} else if header.Typeflag == tar.TypeDir && t.filter != nil {
				// Decide on the directory now so the filter sees its entry's metadata.
				t.skippedDir(path.Clean(filepath.ToSlash(header.Name)), header)
			}
		}
	}

	// If done reading files then just return io.EOF
	// errors for each NextFile() call
	if t.idx >= len(t.files) {
		return nil, io.EOF
	}

	f := t.files[t.idx]
	t.idx++

	cleanedPath := formatPath(f.name, "", t.pathFormat)
	d := NewDescriptor(filepath.Join(t.baseURL, cleanedPath), cleanedPath, f.reader)
	return d, nil
}

// Next implements the storage.Iterator interface.
// It iterates to the next policy or data file in the directory tree
// and returns a storage.Update for the file.
func (it *iterator) Next() (*storage.Update, error) {
	if it.files == nil {
		it.files = []file{}

		for _, item := range it.raw {
			f := file{name: item.Path}

			p, err := getFileStoragePath(f.name)
			if err != nil {
				return nil, err
			}

			f.path = p
			f.raw = item.Value
			it.files = append(it.files, f)
		}

		slices.SortFunc(it.files, func(a, b file) int {
			return cmp.Compare(len(a.path), len(b.path))
		})
	}

	// If done reading files then just return io.EOF
	// errors for each NextFile() call
	if it.idx >= len(it.files) {
		return nil, io.EOF
	}

	f := it.files[it.idx]
	it.idx++

	var isPolicy bool
	if strings.HasSuffix(f.name, RegoExt) {
		isPolicy = true
	}

	return &storage.Update{
		Path:     f.path,
		Value:    f.raw,
		IsPolicy: isPolicy,
	}, nil
}

type iterator struct {
	raw   []Raw
	files []file
	idx   int
}

func NewIterator(raw []Raw) storage.Iterator {
	it := iterator{
		raw: raw,
	}
	return &it
}

// skippedDir reports whether dir, a cleaned slash path, or a directory above it
// is excluded by the filter. Archives need not have entries for directories,
// nor list them before their contents, so each directory is filtered when first
// seen and the result cached. hdr is dir's entry, or nil if none has been read.
func (t *tarballLoader) skippedDir(dir string, hdr *tar.Header) bool {
	key := strings.Trim(dir, "/")
	if key == "" || key == "." { // the archive root
		return false
	}
	if skip, ok := t.skipDir[key]; ok {
		return skip
	}
	if hdr == nil {
		hdr = &tar.Header{Name: dir + "/", Typeflag: tar.TypeDir}
	}
	skip := t.skippedDir(path.Dir(dir), nil) ||
		t.filter(filepath.ToSlash(hdr.Name), hdr.FileInfo(), getdepth(hdr.Name, true))
	t.skipDir[key] = skip
	return skip
}

func getdepth(p string, isDir bool) int {
	p = path.Clean(filepath.ToSlash(p))
	if !isDir {
		p = path.Dir(p)
	}
	return segmentCount(strings.Trim(p, "/"))
}

// segmentCount avoids the []string allocation of len(strings.Split(path, "/")).
func segmentCount(path string) int {
	return strings.Count(path, "/") + 1
}

// manifestDir returns the slash-separated directory holding the manifest
// among the given slash-separated file names, or "" if there is no manifest.
// Manifests in more than one directory are an error.
func manifestDir(names []string) (string, error) {
	var dir, found string
	for _, name := range names {
		if base := path.Base(name); base != ManifestExt && base != ManifestProtoExt {
			continue
		}
		if found != "" && path.Dir(name) != dir {
			return "", fmt.Errorf("bundle contains manifest files in multiple directories: %q and %q", found, name)
		}
		dir, found = path.Dir(name), name
	}
	return dir, nil
}

// inDir reports whether the slash-separated name is inside dir.
func inDir(name, dir string) bool {
	return dir == "." || strings.HasPrefix(name, dir+"/")
}

// rerootAtManifest finds the manifest directory among files under root, and
// returns the files inside it along with that directory's path relative to
// root. All paths are slash-separated. The offset is "" when the manifest is
// missing or already at root.
func rerootAtManifest(root string, files []string) (kept []string, offset string, err error) {
	dir, err := manifestDir(files)
	if err != nil || dir == "" || dir == path.Clean(root) {
		return files, "", err
	}
	for _, f := range files {
		if inDir(f, dir) {
			kept = append(kept, f)
		}
	}
	if root = path.Clean(root); root != "." {
		dir = strings.TrimPrefix(strings.TrimPrefix(dir, root), "/")
	}
	return kept, dir, nil
}

// rootAtManifest moves the loader root to the manifest directory, dropping
// files outside of it.
func (d *dirLoader) rootAtManifest() error {
	files := make([]string, len(d.files))
	for i, f := range d.files {
		files[i] = filepath.ToSlash(f)
	}
	kept, offset, err := rerootAtManifest(filepath.ToSlash(d.root), files)
	if err != nil || offset == "" {
		return err
	}
	d.files = d.files[:0]
	for _, f := range kept {
		d.files = append(d.files, filepath.FromSlash(f))
	}
	d.root = filepath.Join(d.root, filepath.FromSlash(offset))
	d.offset = offset
	return nil
}

// RootOffset returns the manifest directory relative to the loader's root.
// The offset is only known after the first NextFile call and is empty before.
func (d *dirLoader) RootOffset() string {
	return d.offset
}

// rootOffsetter is implemented by loaders that moved their root to the
// manifest directory. The offset is slash-separated and relative to the
// original root, and is only known after the first NextFile call. Loaders
// wrapping a directory loader should forward it.
type rootOffsetter interface {
	RootOffset() string
}

func getFileStoragePath(path string) (storage.Path, error) {
	fpath := strings.TrimLeft(filepath.ToSlash(filepath.Dir(path)), "/.")
	if strings.HasSuffix(path, RegoExt) {
		fpath = strings.Trim(filepath.ToSlash(path), "/")
	}

	p, ok := storage.ParsePathEscaped("/" + fpath)
	if !ok {
		return nil, fmt.Errorf("storage path invalid: %v", path)
	}
	return p, nil
}
