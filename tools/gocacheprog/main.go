// Command gocacheprog implements Go's GOCACHEPROG JSON line protocol with an
// atomic local disk store and optional fail-open HTTP remote cache backend.
package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type cmd string

const (
	cmdGet   cmd = "get"
	cmdPut   cmd = "put"
	cmdClose cmd = "close"
)

type request struct {
	ID       int64  `json:"ID"`
	Command  cmd    `json:"Command"`
	ActionID []byte `json:"ActionID,omitempty"`
	OutputID []byte `json:"OutputID,omitempty"`
	BodySize int64  `json:"BodySize,omitempty"`
}

type response struct {
	ID            int64      `json:"ID"`
	Err           string     `json:"Err,omitempty"`
	KnownCommands []cmd      `json:"KnownCommands,omitempty"`
	Miss          bool       `json:"Miss,omitempty"`
	OutputID      []byte     `json:"OutputID,omitempty"`
	Size          int64      `json:"Size,omitempty"`
	Time          *time.Time `json:"Time,omitempty"`
	DiskPath      string     `json:"DiskPath,omitempty"`
}

type metaRecord struct {
	OutputID []byte    `json:"output_id"`
	Size     int64     `json:"size"`
	Time     time.Time `json:"time"`
}

type store struct {
	dir        string
	remoteURL  string
	token      string
	httpClient *http.Client
}

func newStore(dir, remoteURL, token string) (*store, error) {
	if dir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			base = os.TempDir()
		}
		dir = filepath.Join(base, "aiplex-gocacheprog")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	// #nosec G703 -- CI cache helper: paths under the configured cache directory, named by hex-encoded IDs
	if err := os.MkdirAll(absDir, 0o755); err != nil {
		return nil, err
	}
	remoteURL = strings.TrimRight(strings.TrimSpace(remoteURL), "/")
	return &store{
		dir:       absDir,
		remoteURL: remoteURL,
		token:     strings.TrimSpace(token),
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}, nil
}

func (s *store) paths(actionID []byte) (string, string, string, error) {
	if len(actionID) == 0 {
		return "", "", "", errors.New("empty action id")
	}
	key := hex.EncodeToString(actionID)
	prefix := key
	if len(prefix) > 2 {
		prefix = prefix[:2]
	}
	sub := filepath.Join(s.dir, prefix)
	return sub, filepath.Join(sub, key), filepath.Join(sub, key+".meta"), nil
}

func (s *store) get(actionID []byte) response {
	_, dataPath, metaPath, err := s.paths(actionID)
	if err != nil {
		return response{Miss: true}
	}
	if resp, ok := s.getLocal(dataPath, metaPath); ok {
		return resp
	}
	if s.remoteURL != "" {
		if resp, ok := s.getRemote(actionID); ok {
			return resp
		}
	}
	return response{Miss: true}
}

func (s *store) getLocal(dataPath, metaPath string) (response, bool) {
	// #nosec G703 -- CI cache helper: paths under the configured cache directory, named by hex-encoded IDs
	rawMeta, err := os.ReadFile(metaPath)
	if err != nil {
		return response{}, false
	}
	var m metaRecord
	if err := json.Unmarshal(rawMeta, &m); err != nil {
		return response{}, false
	}
	// #nosec G703 -- CI cache helper: paths under the configured cache directory, named by hex-encoded IDs
	info, err := os.Stat(dataPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() != m.Size {
		return response{}, false
	}
	t := m.Time
	return response{
		OutputID: m.OutputID,
		Size:     m.Size,
		Time:     &t,
		DiskPath: dataPath,
	}, true
}

func (s *store) getRemote(actionID []byte) (response, bool) {
	key := hex.EncodeToString(actionID)
	// #nosec G704 -- CI cache helper: remote URL from the operator's flag, key is hex-encoded
	req, err := http.NewRequest(http.MethodGet, s.remoteURL+"/v1/go-cache/"+key, nil)
	if err != nil {
		return response{}, false
	}
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	// #nosec G704 -- CI cache helper: remote URL from the operator's flag, key is hex-encoded
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return response{}, false
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return response{}, false
	}
	outHeader := strings.TrimSpace(resp.Header.Get("X-Aiplex-Output-ID"))
	if outHeader == "" {
		return response{}, false
	}
	outputID, err := base64.StdEncoding.DecodeString(outHeader)
	if err != nil {
		return response{}, false
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return response{}, false
	}
	putTime := time.Now().UTC()
	if rawTime := strings.TrimSpace(resp.Header.Get("X-Aiplex-Time")); rawTime != "" {
		if parsed, parseErr := time.Parse(time.RFC3339Nano, rawTime); parseErr == nil {
			putTime = parsed.UTC()
		}
	}
	dataPath, err := s.putLocal(actionID, outputID, body, putTime)
	if err != nil {
		return response{}, false
	}
	return response{
		OutputID: outputID,
		Size:     int64(len(body)),
		Time:     &putTime,
		DiskPath: dataPath,
	}, true
}

func (s *store) put(actionID, outputID, body []byte) response {
	now := time.Now().UTC()
	dataPath, err := s.putLocal(actionID, outputID, body, now)
	if err != nil {
		return response{Err: err.Error()}
	}
	if s.remoteURL != "" {
		s.putRemote(actionID, outputID, body, now)
	}
	return response{
		OutputID: outputID,
		Size:     int64(len(body)),
		Time:     &now,
		DiskPath: dataPath,
	}
}

func (s *store) putLocal(actionID, outputID, body []byte, ts time.Time) (string, error) {
	sub, dataPath, metaPath, err := s.paths(actionID)
	if err != nil {
		return "", err
	}
	// #nosec G703 -- CI cache helper: paths under the configured cache directory, named by hex-encoded IDs
	if err := os.MkdirAll(sub, 0o755); err != nil {
		return "", err
	}
	if err := writeAtomic(sub, dataPath, body); err != nil {
		return "", err
	}
	metaBytes, err := json.Marshal(metaRecord{
		OutputID: outputID,
		Size:     int64(len(body)),
		Time:     ts,
	})
	if err != nil {
		return "", err
	}
	if err := writeAtomic(sub, metaPath, metaBytes); err != nil {
		return "", err
	}
	return dataPath, nil
}

func (s *store) putRemote(actionID, outputID, body []byte, ts time.Time) {
	key := hex.EncodeToString(actionID)
	// #nosec G704 -- CI cache helper: remote URL from the operator's flag, key is hex-encoded
	req, err := http.NewRequest(http.MethodPut, s.remoteURL+"/v1/go-cache/"+key, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Aiplex-Output-ID", base64.StdEncoding.EncodeToString(outputID))
	req.Header.Set("X-Aiplex-Time", ts.Format(time.RFC3339Nano))
	req.Header.Set("Content-Length", strconv.Itoa(len(body)))
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	// #nosec G704 -- CI cache helper: remote URL from the operator's flag, key is hex-encoded
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return
	}
	if _, copyErr := io.Copy(io.Discard, resp.Body); copyErr != nil {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
		return
	}
	if closeErr := resp.Body.Close(); closeErr != nil {
		_ = closeErr
	}
}

func writeAtomic(dir, targetPath string, data []byte) error {
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			// #nosec G703 -- CI cache helper: paths under the configured cache directory, named by hex-encoded IDs
			if rmErr := os.Remove(tmpName); rmErr != nil {
				_ = rmErr
			}
		}
	}()
	if _, err := f.Write(data); err != nil {
		if closeErr := f.Close(); closeErr != nil {
			return errors.Join(err, closeErr)
		}
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		if closeErr := f.Close(); closeErr != nil {
			return errors.Join(err, closeErr)
		}
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// #nosec G703 -- CI cache helper: paths under the configured cache directory, named by hex-encoded IDs
	if err := os.Rename(tmpName, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func serve(r io.Reader, w io.Writer, st *store) error {
	bw := bufio.NewWriter(w)
	var writeMu sync.Mutex
	send := func(resp response) error {
		payload, err := json.Marshal(resp)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		if _, err := bw.Write(append(payload, '\n')); err != nil {
			return err
		}
		return bw.Flush()
	}

	if err := send(response{
		ID:            0,
		KnownCommands: []cmd{cmdGet, cmdPut, cmdClose},
	}); err != nil {
		return err
	}

	dec := json.NewDecoder(r)
	var wg sync.WaitGroup
	var sendErrMu sync.Mutex
	var firstSendErr error
	recordSend := func(resp response) {
		if err := send(resp); err != nil {
			sendErrMu.Lock()
			if firstSendErr == nil {
				firstSendErr = err
			}
			sendErrMu.Unlock()
		}
	}

	for {
		var req request
		if err := dec.Decode(&req); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			wg.Wait()
			return err
		}

		var body []byte
		if req.Command == cmdPut && req.BodySize > 0 {
			if err := dec.Decode(&body); err != nil {
				wg.Wait()
				return fmt.Errorf("decode body for request %d: %w", req.ID, err)
			}
		}

		switch req.Command {
		case cmdGet:
			reqCopy := req
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp := st.get(reqCopy.ActionID)
				resp.ID = reqCopy.ID
				recordSend(resp)
			}()
		case cmdPut:
			reqCopy := req
			bodyCopy := body
			wg.Add(1)
			go func() {
				defer wg.Done()
				if reqCopy.BodySize > 0 && int64(len(bodyCopy)) != reqCopy.BodySize {
					recordSend(response{
						ID:  reqCopy.ID,
						Err: fmt.Sprintf("body size mismatch: got %d want %d", len(bodyCopy), reqCopy.BodySize),
					})
					return
				}
				resp := st.put(reqCopy.ActionID, reqCopy.OutputID, bodyCopy)
				resp.ID = reqCopy.ID
				recordSend(resp)
			}()
		case cmdClose:
			wg.Wait()
			recordSend(response{ID: req.ID})
			sendErrMu.Lock()
			err := firstSendErr
			sendErrMu.Unlock()
			return err
		default:
			recordSend(response{
				ID:  req.ID,
				Err: fmt.Sprintf("unsupported command %q", req.Command),
			})
		}
	}

	wg.Wait()
	sendErrMu.Lock()
	err := firstSendErr
	sendErrMu.Unlock()
	return err
}

func main() {
	defaultDir := os.Getenv("GOCACHEPROG_DIR")
	defaultRemote := os.Getenv("AIPLEX_GOCACHE_URL")
	dir := flag.String("dir", defaultDir, "local cache directory")
	remoteURL := flag.String("remote-url", defaultRemote, "optional HTTP remote cache base URL")
	flag.Parse()

	st, err := newStore(*dir, *remoteURL, os.Getenv("AIPLEX_GOCACHE_TOKEN"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "gocacheprog: init store: %v\n", err)
		os.Exit(2)
	}
	if err := serve(os.Stdin, os.Stdout, st); err != nil {
		fmt.Fprintf(os.Stderr, "gocacheprog: %v\n", err)
		os.Exit(1)
	}
}
