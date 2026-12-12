package network

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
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
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &localFileServer{base: "http://" + l.Addr().String()}
	if _, err := rand.Read(s.secret[:]); err != nil {
		l.Close()
		return nil, err
	}
	s.server = &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	go s.server.Serve(l)
	return s, nil
}

func (s *localFileServer) sign(rootEnc, fileEnc, mimeEnc string) []byte {
	h := hmac.New(sha256.New, s.secret[:])
	h.Write([]byte(rootEnc + "\x00" + fileEnc + "\x00" + mimeEnc))
	return h.Sum(nil)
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
	if "http://"+req.Host != s.base {
		http.Error(w, "invalid host", http.StatusForbidden)
		return
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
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
