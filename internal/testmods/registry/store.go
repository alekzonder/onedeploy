package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alekzonder/onedeploy/internal/fsutil"
)

// store keeps the registry's content in a directory:
//
//	blobs/sha256/<hex>                    every blob and every manifest, by digest
//	uploads/<id>                          the data of an upload in progress
//	repos/<name>/_manifests/<hex>         a manifest of the repository: its media type
//	repos/<name>/_tags/<tag>              a tag of the repository: the digest it names
//
// A path component of a repository name never starts with "_", so the
// directories of a repository never clash with those of a nested one.
// Every file appears by a rename, never half written.
type store struct {
	dir string
}

var errUnknown = errors.New("unknown")

// newStore opens the content in dir, made when missing. Uploads a run
// that ended left in progress are removed: no client can finish them.
func newStore(dir string) (*store, error) {
	if err := os.RemoveAll(filepath.Join(dir, "uploads")); err != nil {
		return nil, err
	}
	for _, d := range []string{"blobs/sha256", "uploads", "repos"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return nil, err
		}
	}
	return &store{dir: dir}, nil
}

func (s *store) blobPath(digest string) string {
	return filepath.Join(s.dir, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:"))
}

func (s *store) uploadPath(id string) string { return filepath.Join(s.dir, "uploads", id) }

func (s *store) repoPath(name string) string {
	return filepath.Join(s.dir, "repos", filepath.FromSlash(name))
}

// openBlob opens a blob; errUnknown when there is none.
func (s *store) openBlob(digest string) (*os.File, error) {
	f, err := os.Open(s.blobPath(digest))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errUnknown
	}
	return f, err
}

func (s *store) hasBlob(digest string) bool {
	_, err := os.Stat(s.blobPath(digest))
	return err == nil
}

// putBlob stores data under its digest.
func (s *store) putBlob(data []byte) (string, error) {
	d := sha256Digest(data)
	if s.hasBlob(d) {
		return d, nil
	}
	return d, fsutil.WriteFileAtomic(s.blobPath(d), data, 0o644)
}

// startUpload makes an empty upload and returns its id.
func (s *store) startUpload() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b)
	f, err := os.OpenFile(s.uploadPath(id), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	return id, f.Close()
}

// uploadSize is the bytes an upload has; errUnknown when there is none.
func (s *store) uploadSize(id string) (int64, error) {
	fi, err := os.Stat(s.uploadPath(id))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, errUnknown
	}
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// errTooLarge is an upload or a manifest over its bound.
var errTooLarge = errors.New("too large")

// appendUpload appends what r gives to the upload, which may hold at most
// max bytes in all, and returns its new size.
func (s *store) appendUpload(id string, r io.Reader, max int64) (int64, error) {
	f, err := os.OpenFile(s.uploadPath(id), os.O_WRONLY|os.O_APPEND, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, errUnknown
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	left := max - fi.Size()
	n, err := io.Copy(f, io.LimitReader(r, left+1))
	if err != nil {
		return 0, err
	}
	if n > left {
		_ = f.Truncate(fi.Size())
		return 0, errTooLarge
	}
	return fi.Size() + n, f.Close()
}

// finishUpload checks the upload against the digest and makes it the blob
// of the digest. The upload is gone afterwards, also when it does not
// match.
func (s *store) finishUpload(id, digest string) (bool, error) {
	path := s.uploadPath(id)
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, errUnknown
	}
	if err != nil {
		return false, err
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	f.Close()
	if err != nil {
		return false, err
	}
	if "sha256:"+hex.EncodeToString(h.Sum(nil)) != digest {
		os.Remove(path)
		return false, nil
	}
	return true, os.Rename(path, s.blobPath(digest))
}

func (s *store) cancelUpload(id string) error {
	err := os.Remove(s.uploadPath(id))
	if errors.Is(err, fs.ErrNotExist) {
		return errUnknown
	}
	return err
}

// putManifest stores a manifest in the repository and, when tag is not
// empty, points the tag at it.
func (s *store) putManifest(name, tag, mediaType string, body []byte) (string, error) {
	d, err := s.putBlob(body)
	if err != nil {
		return "", err
	}
	repo := s.repoPath(name)
	if err := os.MkdirAll(filepath.Join(repo, "_manifests"), 0o755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(repo, "_tags"), 0o755); err != nil {
		return "", err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(repo, "_manifests", strings.TrimPrefix(d, "sha256:")), []byte(mediaType), 0o644); err != nil {
		return "", err
	}
	if tag != "" {
		if err := fsutil.WriteFileAtomic(filepath.Join(repo, "_tags", tag), []byte(d), 0o644); err != nil {
			return "", err
		}
	}
	return d, nil
}

// hasRepo reports whether a manifest was ever pushed to the repository.
func (s *store) hasRepo(name string) bool {
	_, err := os.Stat(filepath.Join(s.repoPath(name), "_manifests"))
	return err == nil
}

// manifest reads a manifest of the repository by tag or digest: its
// digest, media type and body; errUnknown when the repository does not
// have it.
func (s *store) manifest(name, reference string) (string, string, []byte, error) {
	repo := s.repoPath(name)
	d := reference
	if !digestRE.MatchString(reference) {
		b, err := os.ReadFile(filepath.Join(repo, "_tags", reference))
		if errors.Is(err, fs.ErrNotExist) {
			return "", "", nil, errUnknown
		}
		if err != nil {
			return "", "", nil, err
		}
		d = string(b)
	}
	mediaType, err := os.ReadFile(filepath.Join(repo, "_manifests", strings.TrimPrefix(d, "sha256:")))
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", nil, errUnknown
	}
	if err != nil {
		return "", "", nil, err
	}
	body, err := os.ReadFile(s.blobPath(d))
	if err != nil {
		return "", "", nil, fmt.Errorf("the manifest %s: %w", d, err)
	}
	return d, string(mediaType), body, nil
}

// tags lists the tags of the repository, sorted.
func (s *store) tags(name string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.repoPath(name), "_tags"))
	if err != nil {
		return nil, err
	}
	var tags []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") { // a temp file of a write
			tags = append(tags, e.Name())
		}
	}
	slices.Sort(tags)
	return tags, nil
}

func sha256Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}
