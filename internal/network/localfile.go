package network

import (
	"crypto/hmac"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// localFileServer serves verified local podcast audio files over loopback HTTP
// using http.ServeContent so WebView <audio> elements get reliable HTTP Range
// seeking across macOS, Linux, and Windows in all proxy modes.
type localFileServer struct {
	secret [32]byte
	base   string
	server *http.Server
}

func newLocalFileServer() (*localFileServer, error) {
	s := &localFileServer{}
	base, secret, srv, err := startLoopbackServer(s)
	if err != nil {
		return nil, err
	}
	s.base, s.secret, s.server = base, secret, srv
	return s, nil
}

func (s *localFileServer) sign(rootEnc, fileEnc, mimeEnc string) []byte {
	return hmacSign(&s.secret, rootEnc, fileEnc, mimeEnc)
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
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if ct := strings.TrimSpace(string(mimeBytes)); ct != "" && !strings.ContainsAny(ct, "\r\n") {
		w.Header().Set("Content-Type", ct)
	}
	http.ServeContent(w, req, filepath.Base(canonFile), info.ModTime(), f)
}

func (s *localFileServer) Close() {
	if s != nil && s.server != nil {
		s.server.Close()
	}
}
