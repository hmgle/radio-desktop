package network

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

type approvedLocalFile struct {
	gen                           uint64
	canonPath, contentType        string
	expectedSize, expectedMtimeNs int64
}

type localFileServer struct {
	loopbackServer
	approvedMu  sync.RWMutex
	approvedGen uint64
	approved    map[string]approvedLocalFile
}

func newLocalFileServer() (*localFileServer, error) {
	s := &localFileServer{approved: make(map[string]approvedLocalFile)}
	return s, s.start(s)
}

func evalAbs(p string) (string, error) {
	c, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	return filepath.Abs(c)
}

func checkRegularFileInfo(info os.FileInfo, expectedSize, expectedMtimeNs int64) error {
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	if expectedSize >= 0 && info.Size() != expectedSize {
		return errors.New("local file size changed")
	}
	if expectedMtimeNs != 0 && info.ModTime().UnixNano() != expectedMtimeNs {
		return errors.New("local file modified")
	}
	return nil
}

func verifyContainedFile(rootDir, filePath string) (string, string, error) {
	if rootDir == "" || filePath == "" {
		return "", "", errors.New("invalid local file path")
	}
	canonRoot, err := evalAbs(rootDir)
	if err != nil {
		return "", "", err
	}
	canonFile, err := evalAbs(filePath)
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
	return canonRoot, canonFile, checkRegularFileInfo(info, -1, 0)
}

func (s *localFileServer) fileURL(rootDir, filePath, contentType string) (string, error) {
	canonRoot, canonFile, err := verifyContainedFile(rootDir, filePath)
	if err != nil {
		return "", err
	}
	rEnc, fEnc, mEnc := b64Enc([]byte(canonRoot)), b64Enc([]byte(canonFile)), b64Enc([]byte(contentType))
	return s.base + "/local/" + b64Enc(hmacSign(&s.secret, rEnc, fEnc, mEnc)) + "/" + rEnc + "/" + fEnc + "/" + mEnc, nil
}

func (s *localFileServer) registerApprovedFile(itemID, filePath, contentType string, expectedSize, expectedMtimeNs int64) (string, error) {
	if strings.TrimSpace(itemID) == "" || strings.TrimSpace(filePath) == "" {
		return "", errors.New("invalid approved local file")
	}
	canonFile, err := evalAbs(filePath)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonFile)
	if err != nil {
		return "", err
	}
	if err := checkRegularFileInfo(info, expectedSize, expectedMtimeNs); err != nil {
		return "", err
	}
	s.approvedMu.Lock()
	s.approvedGen++
	gen := s.approvedGen
	s.approved[itemID] = approvedLocalFile{gen, canonFile, contentType, info.Size(), info.ModTime().UnixNano()}
	s.approvedMu.Unlock()
	idEnc, genStr := b64Enc([]byte(itemID)), strconv.FormatUint(gen, 10)
	return s.base + "/local-item/" + b64Enc(hmacSign(&s.secret, "approved", idEnc, genStr)) + "/" + idEnc + "/" + genStr, nil
}

func (s *localFileServer) revokeApprovedFile(itemID string) {
	if s != nil && itemID != "" {
		s.approvedMu.Lock()
		delete(s.approved, itemID)
		s.approvedMu.Unlock()
	}
}

func (s *localFileServer) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !checkLoopbackRequest(w, req, s.base) {
		return
	}
	parts := strings.Split(strings.TrimPrefix(req.URL.Path, "/"), "/")
	var canonFile, contentType string
	var expectedSize, expectedMtimeNs int64 = -1, 0
	switch {
	case len(parts) == 4 && parts[0] == "local-item":
		if !verifyHMAC(&s.secret, parts[1], "approved", parts[2], parts[3]) {
			http.Error(w, "invalid token", http.StatusForbidden)
			return
		}
		idBytes, e1 := b64Dec(parts[2])
		gen, e2 := strconv.ParseUint(parts[3], 10, 64)
		if e1 != nil || e2 != nil {
			http.Error(w, "invalid item request", http.StatusBadRequest)
			return
		}
		s.approvedMu.RLock()
		entry, ok := s.approved[string(idBytes)]
		s.approvedMu.RUnlock()
		if !ok || entry.gen != gen {
			http.NotFound(w, req)
			return
		}
		canonFile, contentType, expectedSize, expectedMtimeNs = entry.canonPath, entry.contentType, entry.expectedSize, entry.expectedMtimeNs
	case len(parts) == 5 && parts[0] == "local":
		if !verifyHMAC(&s.secret, parts[1], parts[2], parts[3], parts[4]) {
			http.Error(w, "invalid token", http.StatusForbidden)
			return
		}
		rootB, e1 := b64Dec(parts[2])
		fileB, e2 := b64Dec(parts[3])
		mimeB, e3 := b64Dec(parts[4])
		if e1 != nil || e2 != nil || e3 != nil {
			http.Error(w, "invalid path encoding", http.StatusBadRequest)
			return
		}
		var err error
		if _, canonFile, err = verifyContainedFile(string(rootB), string(fileB)); err != nil {
			http.NotFound(w, req)
			return
		}
		contentType = string(mimeB)
	default:
		http.NotFound(w, req)
		return
	}
	f, err := os.Open(canonFile)
	if err != nil {
		http.NotFound(w, req)
		return
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || checkRegularFileInfo(info, expectedSize, expectedMtimeNs) != nil {
		http.NotFound(w, req)
	} else {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		if ct := strings.TrimSpace(contentType); ct != "" && !strings.ContainsAny(ct, "\r\n") {
			w.Header().Set("Content-Type", ct)
		}
		http.ServeContent(w, req, filepath.Base(canonFile), info.ModTime(), f)
	}
}

func (s *localFileServer) Close() {
	if s != nil && s.server != nil {
		s.approvedMu.Lock()
		clear(s.approved)
		s.approvedMu.Unlock()
		s.server.Close()
	}
}
