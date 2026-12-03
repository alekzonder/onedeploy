package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// Bounds of what the registry takes.
const (
	maxBlob     = 512 << 20
	maxManifest = 4 << 20
)

var (
	// pathComponent is a component of a repository name, as the docker
	// reference grammar has it.
	pathComponent = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$`)
	tagRE         = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	digestRE      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	uploadIDRE    = regexp.MustCompile(`^[0-9a-f]{32}$`)
	contentRange  = regexp.MustCompile(`^(?:bytes[ =])?([0-9]+)-([0-9]+)$`)
)

// server is the HTTP handler of the Registry HTTP API v2.
type server struct {
	store       *store
	maxBlob     int64
	maxManifest int64
}

func newServer(dir string) (*server, error) {
	s, err := newStore(dir)
	if err != nil {
		return nil, err
	}
	return &server{store: s, maxBlob: maxBlob, maxManifest: maxManifest}, nil
}

// route is a request to a repository: /v2/<name>/<kind>/<reference>.
type route struct {
	name      string
	kind      string // blobs, uploads, manifests, tags
	reference string // a digest, an upload id (or "" to start one), a tag or digest
}

// parseRoute splits the path after /v2/ from its end, as a name may have
// any number of components.
func parseRoute(p string) (route, bool) {
	segs := strings.Split(p, "/")
	n := len(segs)
	var r route
	switch {
	case n >= 3 && segs[n-2] == "tags" && segs[n-1] == "list":
		r = route{name: strings.Join(segs[:n-2], "/"), kind: "tags"}
	case n >= 4 && segs[n-3] == "blobs" && segs[n-2] == "uploads":
		r = route{name: strings.Join(segs[:n-3], "/"), kind: "uploads", reference: segs[n-1]}
	case n >= 3 && segs[n-2] == "blobs":
		r = route{name: strings.Join(segs[:n-2], "/"), kind: "blobs", reference: segs[n-1]}
	case n >= 3 && segs[n-2] == "manifests":
		r = route{name: strings.Join(segs[:n-2], "/"), kind: "manifests", reference: segs[n-1]}
	default:
		return route{}, false
	}
	return r, true
}

func validName(name string) bool {
	if name == "" || len(name) > 255 {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if !pathComponent.MatchString(seg) {
			return false
		}
	}
	return true
}

func (g *server) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	if req.URL.Path == "/v2/" || req.URL.Path == "/v2" {
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			writeError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "the method is not supported")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
		return
	}
	p, ok := strings.CutPrefix(req.URL.Path, "/v2/")
	r, found := parseRoute(p)
	if !ok || !found {
		writeError(w, http.StatusNotFound, "UNSUPPORTED", "no such route of the registry API")
		return
	}
	if !validName(r.name) {
		writeError(w, http.StatusBadRequest, "NAME_INVALID", "invalid repository name "+strconv.Quote(r.name))
		return
	}
	switch r.kind {
	case "tags":
		g.serveTags(w, req, r)
	case "uploads":
		g.serveUploads(w, req, r)
	case "blobs":
		g.serveBlob(w, req, r)
	case "manifests":
		g.serveManifest(w, req, r)
	}
}

// --- errors -----------------------------------------------------------------

func writeError(w http.ResponseWriter, status int, code, message string) {
	body, _ := json.Marshal(map[string]any{"errors": []map[string]string{{"code": code, "message": message}}})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func internalError(w http.ResponseWriter, err error) {
	writeError(w, http.StatusInternalServerError, "UNKNOWN", err.Error())
}

func unsupported(w http.ResponseWriter) {
	writeError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "the method is not supported")
}

// --- blobs ------------------------------------------------------------------

func (g *server) serveBlob(w http.ResponseWriter, req *http.Request, r route) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		unsupported(w)
		return
	}
	if !digestRE.MatchString(r.reference) {
		writeError(w, http.StatusBadRequest, "DIGEST_INVALID", "invalid digest "+strconv.Quote(r.reference))
		return
	}
	f, err := g.store.openBlob(r.reference)
	if errors.Is(err, errUnknown) {
		writeError(w, http.StatusNotFound, "BLOB_UNKNOWN", "blob unknown to registry")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", r.reference)
	w.Header().Set("Etag", `"`+r.reference+`"`)
	// ServeContent answers HEAD and ranges.
	http.ServeContent(w, req, "", fi.ModTime(), f)
}

// --- uploads ----------------------------------------------------------------

func (g *server) serveUploads(w http.ResponseWriter, req *http.Request, r route) {
	if r.reference == "" {
		if req.Method != http.MethodPost {
			unsupported(w)
			return
		}
		g.startUpload(w, req, r)
		return
	}
	if !uploadIDRE.MatchString(r.reference) {
		writeError(w, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", "blob upload unknown to registry")
		return
	}
	switch req.Method {
	case http.MethodGet:
		g.uploadStatus(w, r)
	case http.MethodPatch:
		g.patchUpload(w, req, r)
	case http.MethodPut:
		g.putUpload(w, req, r)
	case http.MethodDelete:
		if err := g.store.cancelUpload(r.reference); errors.Is(err, errUnknown) {
			writeError(w, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", "blob upload unknown to registry")
		} else if err != nil {
			internalError(w, err)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		unsupported(w)
	}
}

// startUpload is POST .../blobs/uploads/: with ?digest= the body is the
// whole blob (a monolithic upload); otherwise, also with ?mount= (a
// cross-repository mount is not done: the client uploads the blob), it
// starts an upload.
func (g *server) startUpload(w http.ResponseWriter, req *http.Request, r route) {
	if digest := req.URL.Query().Get("digest"); digest != "" {
		g.monolithic(w, req, r, digest)
		return
	}
	id, err := g.store.startUpload()
	if err != nil {
		internalError(w, err)
		return
	}
	uploadHeaders(w, r.name, id, 0)
	w.WriteHeader(http.StatusAccepted)
}

func (g *server) monolithic(w http.ResponseWriter, req *http.Request, r route, digest string) {
	if !digestRE.MatchString(digest) {
		writeError(w, http.StatusBadRequest, "DIGEST_INVALID", "invalid digest "+strconv.Quote(digest))
		return
	}
	data, err := io.ReadAll(io.LimitReader(req.Body, g.maxBlob+1))
	if err != nil {
		internalError(w, err)
		return
	}
	if int64(len(data)) > g.maxBlob {
		writeError(w, http.StatusRequestEntityTooLarge, "SIZE_INVALID", fmt.Sprintf("a blob is at most %d bytes", g.maxBlob))
		return
	}
	if sha256Digest(data) != digest {
		writeError(w, http.StatusBadRequest, "DIGEST_INVALID", "the content does not match the digest "+digest)
		return
	}
	if _, err := g.store.putBlob(data); err != nil {
		internalError(w, err)
		return
	}
	blobCreated(w, r.name, digest)
}

// uploadHeaders are the headers of an answer about an upload in progress.
func uploadHeaders(w http.ResponseWriter, name, id string, size int64) {
	w.Header().Set("Location", "/v2/"+name+"/blobs/uploads/"+id)
	w.Header().Set("Docker-Upload-UUID", id)
	end := size - 1
	if end < 0 {
		end = 0
	}
	w.Header().Set("Range", fmt.Sprintf("0-%d", end))
	w.Header().Set("Content-Length", "0")
}

func blobCreated(w http.ResponseWriter, name, digest string) {
	w.Header().Set("Location", "/v2/"+name+"/blobs/"+digest)
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusCreated)
}

func (g *server) uploadStatus(w http.ResponseWriter, r route) {
	size, err := g.store.uploadSize(r.reference)
	if errors.Is(err, errUnknown) {
		writeError(w, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", "blob upload unknown to registry")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	uploadHeaders(w, r.name, r.reference, size)
	w.WriteHeader(http.StatusNoContent)
}

// appendBody appends the body of a PATCH or a PUT to the upload. A
// Content-Range, when given, must start where the upload ends. It writes
// the error answer itself and returns false then.
func (g *server) appendBody(w http.ResponseWriter, req *http.Request, r route) (int64, bool) {
	size, err := g.store.uploadSize(r.reference)
	if errors.Is(err, errUnknown) {
		writeError(w, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", "blob upload unknown to registry")
		return 0, false
	}
	if err != nil {
		internalError(w, err)
		return 0, false
	}
	if cr := req.Header.Get("Content-Range"); cr != "" {
		m := contentRange.FindStringSubmatch(cr)
		if m == nil || m[1] != strconv.FormatInt(size, 10) {
			uploadHeaders(w, r.name, r.reference, size)
			writeError(w, http.StatusRequestedRangeNotSatisfiable, "BLOB_UPLOAD_INVALID",
				fmt.Sprintf("Content-Range %q does not continue the upload of %d bytes", cr, size))
			return 0, false
		}
	}
	size, err = g.store.appendUpload(r.reference, req.Body, g.maxBlob)
	switch {
	case errors.Is(err, errUnknown):
		writeError(w, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", "blob upload unknown to registry")
		return 0, false
	case errors.Is(err, errTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "SIZE_INVALID", fmt.Sprintf("a blob is at most %d bytes", g.maxBlob))
		return 0, false
	case err != nil:
		internalError(w, err)
		return 0, false
	}
	return size, true
}

func (g *server) patchUpload(w http.ResponseWriter, req *http.Request, r route) {
	size, ok := g.appendBody(w, req, r)
	if !ok {
		return
	}
	uploadHeaders(w, r.name, r.reference, size)
	w.WriteHeader(http.StatusAccepted)
}

// putUpload ends an upload: the body, if any, is its last chunk; what was
// received must match ?digest=.
func (g *server) putUpload(w http.ResponseWriter, req *http.Request, r route) {
	digest := req.URL.Query().Get("digest")
	if !digestRE.MatchString(digest) {
		writeError(w, http.StatusBadRequest, "DIGEST_INVALID", "the digest "+strconv.Quote(digest)+" is not a sha256 digest")
		return
	}
	if _, ok := g.appendBody(w, req, r); !ok {
		return
	}
	match, err := g.store.finishUpload(r.reference, digest)
	switch {
	case errors.Is(err, errUnknown):
		writeError(w, http.StatusNotFound, "BLOB_UPLOAD_UNKNOWN", "blob upload unknown to registry")
	case err != nil:
		internalError(w, err)
	case !match:
		writeError(w, http.StatusBadRequest, "DIGEST_INVALID", "the content does not match the digest "+digest)
	default:
		blobCreated(w, r.name, digest)
	}
}

// --- manifests --------------------------------------------------------------

func (g *server) serveManifest(w http.ResponseWriter, req *http.Request, r route) {
	if !tagRE.MatchString(r.reference) && !digestRE.MatchString(r.reference) {
		writeError(w, http.StatusBadRequest, "TAG_INVALID", "invalid tag or digest "+strconv.Quote(r.reference))
		return
	}
	switch req.Method {
	case http.MethodGet, http.MethodHead:
		g.getManifest(w, req, r)
	case http.MethodPut:
		g.putManifest(w, req, r)
	default:
		unsupported(w)
	}
}

func (g *server) getManifest(w http.ResponseWriter, req *http.Request, r route) {
	if !g.store.hasRepo(r.name) {
		writeError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository name not known to registry")
		return
	}
	digest, mediaType, body, err := g.store.manifest(r.name, r.reference)
	if errors.Is(err, errUnknown) {
		writeError(w, http.StatusNotFound, "MANIFEST_UNKNOWN", "manifest unknown")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("Etag", `"`+digest+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if req.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

func (g *server) putManifest(w http.ResponseWriter, req *http.Request, r route) {
	body, err := io.ReadAll(io.LimitReader(req.Body, g.maxManifest+1))
	if err != nil {
		internalError(w, err)
		return
	}
	if int64(len(body)) > g.maxManifest {
		writeError(w, http.StatusRequestEntityTooLarge, "SIZE_INVALID", fmt.Sprintf("a manifest is at most %d bytes", g.maxManifest))
		return
	}
	var doc struct {
		MediaType string `json:"mediaType"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		writeError(w, http.StatusBadRequest, "MANIFEST_INVALID", "the manifest is not JSON")
		return
	}
	mediaType, _, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if mediaType == "" {
		mediaType = doc.MediaType
	}
	if mediaType == "" {
		writeError(w, http.StatusBadRequest, "MANIFEST_INVALID", "the manifest has no media type")
		return
	}
	tag := r.reference
	if digestRE.MatchString(r.reference) {
		if sha256Digest(body) != r.reference {
			writeError(w, http.StatusBadRequest, "DIGEST_INVALID", "the manifest does not match the digest "+r.reference)
			return
		}
		tag = ""
	}
	digest, err := g.store.putManifest(r.name, tag, mediaType, bytes.Clone(body))
	if err != nil {
		internalError(w, err)
		return
	}
	w.Header().Set("Location", "/v2/"+r.name+"/manifests/"+digest)
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusCreated)
}

// --- tags -------------------------------------------------------------------

// serveTags lists the tags of a repository; ?n= and ?last= page it.
func (g *server) serveTags(w http.ResponseWriter, req *http.Request, r route) {
	if req.Method != http.MethodGet {
		unsupported(w)
		return
	}
	if !g.store.hasRepo(r.name) {
		writeError(w, http.StatusNotFound, "NAME_UNKNOWN", "repository name not known to registry")
		return
	}
	tags, err := g.store.tags(r.name)
	if err != nil {
		internalError(w, err)
		return
	}
	q := req.URL.Query()
	if last := q.Get("last"); last != "" {
		i := 0
		for i < len(tags) && tags[i] <= last {
			i++
		}
		tags = tags[i:]
	}
	if n, err := strconv.Atoi(q.Get("n")); err == nil && n >= 0 && n < len(tags) {
		tags = tags[:n]
	}
	if tags == nil {
		tags = []string{}
	}
	body, _ := json.Marshal(map[string]any{"name": r.name, "tags": tags})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}
