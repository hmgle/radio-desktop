package network

import (
	"crypto/hmac"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

type approvedLocalFile struct {
	gen             uint64
	canonPath       string
	contentType     string
	expectedSize    int64
	expectedMtimeNs int64
}

// localFileServer serves verified local podcast audio files (under a rootDir)
// and explicitly approved single local audio files (registered by itemID with
// monotonic generation tokens) over loopback HTTP using http.ServeContent.
type localFileServer struct {
	loopbackServer

	approvedMu  sync.RWMutex
	approvedGen uint64
	approved    map[string]approvedLocalFile
}

func newLocalFileServer() (*localFileServer, error) {
	s := &localFileServer{
		approved: make(map[string]approvedLocalFile),
	}
	if err := s.start(s); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *localFileServer) sign(rootEnc, fileEnc, mimeEnc string) []byte {
	return hmacSign(&s.secret, rootEnc, fileEnc, mimeEnc)
}

func (s *localFileServer) signApproved(idEnc, genStr string) []byte {
	return hmacSign(&s.secret, "approved", idEnc, genStr)
}

func (s *localFileServer) fileURL(rootDir, filePath, contentType string) (string, error) {
	canonRoot, canonFile, err := verifyContainedFile(rootDir, filePath)
	if err != nil {
		return "", err
	}
	rootEnc := base64.RawURLEncoding.EncodeToString([]byte(canonRoot))
	fileEnc := base64.RawURLEncoding.EncodeToString([]byte(canonFile))
	mimeEnc := base64.RawURLEncoding.EncodeToString([]byte(contentType))
	sig := base64.RawURLEncoding.EncodeToString(s.sign(rootEnc, fileEnc, mimeEnc))
	return s.base + "/local/" + sig + "/" + rootEnc + "/" + fileEnc + "/" + mimeEnc, nil
}

// registerApprovedFile registers one explicitly authorized regular audio file
// for itemID. Re-registering increments the generation so prior playback tokens
// for relocated or modified files are immediately invalidated.
func (s *localFileServer) registerApprovedFile(itemID, filePath, contentType string, expectedSize, expectedMtimeNs int64) (string, error) {
	if strings.TrimSpace(itemID) == "" || strings.TrimSpace(filePath) == "" {
		return "", errors.New("invalid approved local file")
	}
	canonFile, err := filepath.EvalSymlinks(filePath)
	if err != nil {
		return "", err
	}
	canonFile, err = filepath.Abs(canonFile)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonFile)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	if expectedSize >= 0 && info.Size() != expectedSize {
		return "", errors.New("local file size changed")
	}
	if expectedMtimeNs != 0 && info.ModTime().UnixNano() != expectedMtimeNs {
		return "", errors.New("local file modified")
	}

	s.approvedMu.Lock()
	s.approvedGen++
	gen := s.approvedGen
	s.approved[itemID] = approvedLocalFile{
		gen:             gen,
		canonPath:       canonFile,
		contentType:     contentType,
		expectedSize:    info.Size(),
		expectedMtimeNs: info.ModTime().UnixNano(),
	}
	s.approvedMu.Unlock()

	idEnc := base64.RawURLEncoding.EncodeToString([]byte(itemID))
	genStr := strconv.FormatUint(gen, 10)
	sig := base64.RawURLEncoding.EncodeToString(s.signApproved(idEnc, genStr))
	return s.base + "/local-item/" + sig + "/" + idEnc + "/" + genStr, nil
}

func (s *localFileServer) revokeApprovedFile(itemID string) {
	if s == nil || itemID == "" {
		return
	}
	s.approvedMu.Lock()
	delete(s.approved, itemID)
	s.approvedMu.Unlock()
}

func verifyContainedFile(rootDir, filePath string) (string, string, error) {
	if rootDir == "" || filePath == "" {
		return "", "", errors.New("invalid local file path")
	}
	canonRoot, err := filepath.EvalSymlinks(rootDir)
	if err != nil {
		return "", "", err
	}
	canonRoot, err = filepath.Abs(canonRoot)
	if err != nil {
		return "", "", err
	}
	canonFile, err := filepath.EvalSymlinks(filePath)
	if err != nil {
		return "", "", err
	}
	canonFile, err = filepath.Abs(canonFile)
	if err != nil {
		return "", "", err
	}
	rel, err := filepath.Rel(canonRoot, canonFile)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", errors.New("file outside allowed directory")
	}
	info, err := os.Stat(canonFile)
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() {
		return "", "", errors.New("not a regular file")
	}
	return canonRoot, canonFile, nil
}

func (s *localFileServer) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !checkLoopbackRequest(w, req, s.base) {
		return
	}
	parts := strings.Split(strings.TrimPrefix(req.URL.Path, "/"), "/")
	if len(parts) == 4 && parts[0] == "local-item" {
		s.serveApprovedItem(w, req, parts[1], parts[2], parts[3])
		return
	}
	if len(parts) != 5 || parts[0] != "local" {
		http.NotFound(w, req)
		return
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || !hmac.Equal(sig, s.sign(parts[2], parts[3], parts[4])) {
		http.Error(w, "invalid token", http.StatusForbidden)
		return
	}
	rootBytes, err1 := base64.RawURLEncoding.DecodeString(parts[2])
	fileBytes, err2 := base64.RawURLEncoding.DecodeString(parts[3])
	mimeBytes, err3 := base64.RawURLEncoding.DecodeString(parts[4])
	if err1 != nil || err2 != nil || err3 != nil {
		http.Error(w, "invalid path encoding", http.StatusBadRequest)
		return
	}
	_, canonFile, err := verifyContainedFile(string(rootBytes), string(fileBytes))
	if err != nil {
		http.NotFound(w, req)
		return
	}
	s.serveRegularFile(w, req, canonFile, string(mimeBytes), -1, 0)
}

func (s *localFileServer) serveApprovedItem(w http.ResponseWriter, req *http.Request, sigEnc, idEnc, genStr string) {
	sig, err := base64.RawURLEncoding.DecodeString(sigEnc)
	if err != nil || !hmac.Equal(sig, s.signApproved(idEnc, genStr)) {
		http.Error(w, "invalid token", http.StatusForbidden)
		return
	}
	idBytes, err := base64.RawURLEncoding.DecodeString(idEnc)
	if err != nil {
		http.Error(w, "invalid item id", http.StatusBadRequest)
		return
	}
	gen, err := strconv.ParseUint(genStr, 10, 64)
	if err != nil {
		http.Error(w, "invalid generation", http.StatusBadRequest)
		return
	}
	s.approvedMu.RLock()
	entry, ok := s.approved[string(idBytes)]
	s.approvedMu.RUnlock()
	if !ok || entry.gen != gen {
		http.NotFound(w, req)
		return
	}
	s.serveRegularFile(w, req, entry.canonPath, entry.contentType, entry.expectedSize, entry.expectedMtimeNs)
}

func (s *localFileServer) serveRegularFile(w http.ResponseWriter, req *http.Request, canonFile, contentType string, expectedSize, expectedMtimeNs int64) {
	f, err := os.Open(canonFile)
	if err != nil {
		http.NotFound(w, req)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, req)
		return
	}
	if expectedSize >= 0 && info.Size() != expectedSize {
		http.NotFound(w, req)
		return
	}
	if expectedMtimeNs != 0 && info.ModTime().UnixNano() != expectedMtimeNs {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if ct := strings.TrimSpace(contentType); ct != "" && !strings.ContainsAny(ct, "\r\n") {
		w.Header().Set("Content-Type", ct)
	}
	http.ServeContent(w, req, filepath.Base(canonFile), info.ModTime(), f)
}

func (s *localFileServer) Close() {
	if s != nil && s.server != nil {
		s.approvedMu.Lock()
		s.approved = make(map[string]approvedLocalFile)
		s.approvedMu.Unlock()
		s.server.Close()
	}
}
