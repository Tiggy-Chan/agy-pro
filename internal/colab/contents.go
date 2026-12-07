package colab

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/Tiggy-Chan/agy-pro/internal/vault"
)

const uploadChunkSize = 8 << 20 // 8 MiB per chunk for large Jupyter Contents uploads

// CleanRemotePath validates and normalizes a Colab path for /api/contents/<path>,
// rejecting any ".." traversal segment. Empty or "." defaults to "content".
func CleanRemotePath(remotePath string) (string, error) {
	p := strings.TrimSpace(remotePath)
	p = strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", fmt.Errorf("invalid remote path %q: path traversal ('..') is not allowed", remotePath)
		}
	}
	p = strings.TrimLeft(p, "/")
	if p == "" || p == "." {
		return "content", nil
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", fmt.Errorf("invalid remote path %q", remotePath)
	}
	return cleaned, nil
}

// NormalizeRemotePath normalizes a Colab path for display; invalid paths fall back to "content".
func NormalizeRemotePath(remotePath string) string {
	clean, err := CleanRemotePath(remotePath)
	if err != nil {
		return "content"
	}
	return clean
}

func quoteContentsPath(cleanPath string) string {
	parts := strings.Split(cleanPath, "/")
	for i, seg := range parts {
		parts[i] = url.PathEscape(seg)
	}
	return "/api/contents/" + strings.Join(parts, "/")
}

// ListDir lists files and subdirectories under a remote Colab directory (default "content").
func (c *Client) ListDir(ctx context.Context, sess *SessionRecord, remotePath string) ([]RemoteEntry, error) {
	clean, err := CleanRemotePath(remotePath)
	if err != nil {
		return nil, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := c.runtimeHTTPRequest(reqCtx, sess, http.MethodGet, quoteContentsPath(clean), nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("remote path not found: /%s", clean)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("list /%s failed (HTTP %d): %s", clean, resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var dir struct {
		Name         string          `json:"name"`
		Path         string          `json:"path"`
		Type         string          `json:"type"`
		Size         int64           `json:"size"`
		LastModified string          `json:"last_modified"`
		Content      json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &dir); err != nil {
		return nil, err
	}
	if dir.Type != "directory" {
		return []RemoteEntry{{
			Name:         dir.Name,
			Path:         dir.Path,
			Type:         dir.Type,
			Size:         dir.Size,
			LastModified: dir.LastModified,
		}}, nil
	}
	var entries []RemoteEntry
	if err := json.Unmarshal(dir.Content, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// UploadFile uploads a local file to remotePath on the Colab VM via Jupyter Contents API.
func (c *Client) UploadFile(ctx context.Context, sess *SessionRecord, localPath, remotePath string) error {
	clean, err := CleanRemotePath(remotePath)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}
	filename := path.Base(clean)

	if len(data) <= uploadChunkSize {
		payload := map[string]any{
			"name":    filename,
			"path":    clean,
			"type":    "file",
			"format":  "base64",
			"content": base64.StdEncoding.EncodeToString(data),
		}
		reqCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		resp, err := c.runtimeHTTPRequest(reqCtx, sess, http.MethodPut, quoteContentsPath(clean), nil, payload)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("upload /%s failed (HTTP %d): %s", clean, resp.StatusCode, strings.TrimSpace(string(body)))
		}
		return nil
	}

	// Chunked upload: chunk=1, 2, ..., -1 (defer cancel strictly after reading & closing body)
	totalChunks := (len(data) + uploadChunkSize - 1) / uploadChunkSize
	uploadChunk := func(idx int, chunkData []byte, chunkNum int) error {
		reqCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		payload := map[string]any{
			"name":    filename,
			"path":    clean,
			"type":    "file",
			"format":  "base64",
			"content": base64.StdEncoding.EncodeToString(chunkData),
			"chunk":   chunkNum,
		}
		resp, err := c.runtimeHTTPRequest(reqCtx, sess, http.MethodPut, quoteContentsPath(clean), nil, payload)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("upload chunk %d/%d of /%s failed (HTTP %d): %s", idx+1, totalChunks, clean, resp.StatusCode, strings.TrimSpace(string(body)))
		}
		return nil
	}
	for i := 0; i < totalChunks; i++ {
		start := i * uploadChunkSize
		end := start + uploadChunkSize
		if end > len(data) {
			end = len(data)
		}
		chunkNum := i + 1
		if i == totalChunks-1 {
			chunkNum = -1
		}
		if err := uploadChunk(i, data[start:end], chunkNum); err != nil {
			return err
		}
	}
	return nil
}

// DownloadFile downloads a remote file from the Colab VM and writes it atomically to localPath.
func (c *Client) DownloadFile(ctx context.Context, sess *SessionRecord, remotePath, localPath string) (int64, error) {
	clean, err := CleanRemotePath(remotePath)
	if err != nil {
		return 0, err
	}
	baseName := path.Base(clean)
	if baseName == "" || baseName == "." || baseName == ".." || baseName == "/" {
		return 0, fmt.Errorf("invalid remote file path %q", remotePath)
	}
	q := url.Values{"content": {"1"}}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	resp, err := c.runtimeHTTPRequest(reqCtx, sess, http.MethodGet, quoteContentsPath(clean), q, nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return 0, fmt.Errorf("remote file not found: /%s", clean)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("download /%s failed (HTTP %d): %s", clean, resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	var doc struct {
		Type    string          `json:"type"`
		Format  string          `json:"format"`
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return 0, fmt.Errorf("decode contents response: %w", err)
	}
	if doc.Type == "directory" {
		return 0, fmt.Errorf("cannot download directory /%s directly", clean)
	}

	var outBytes []byte
	switch doc.Format {
	case "base64":
		var b64 string
		if err := json.Unmarshal(doc.Content, &b64); err != nil {
			return 0, err
		}
		decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(b64, "\n", ""))
		if err != nil {
			return 0, fmt.Errorf("decode base64 file content: %w", err)
		}
		outBytes = decoded
	case "json":
		var pretty json.RawMessage
		if err := json.Unmarshal(doc.Content, &pretty); err == nil {
			outBytes = pretty
		} else {
			outBytes = doc.Content
		}
	default:
		var text string
		if err := json.Unmarshal(doc.Content, &text); err == nil {
			outBytes = []byte(text)
		} else {
			outBytes = doc.Content
		}
	}

	if localPath == "" {
		localPath = baseName
	}
	if info, statErr := os.Stat(localPath); statErr == nil && info.IsDir() {
		localPath = filepath.Join(localPath, baseName)
	}
	if err := vault.AtomicWriteFile(localPath, outBytes, 0o644); err != nil {
		return 0, err
	}
	return int64(len(outBytes)), nil
}

// DeletePath deletes a remote file or empty directory on the Colab VM.
func (c *Client) DeletePath(ctx context.Context, sess *SessionRecord, remotePath string) error {
	clean, err := CleanRemotePath(remotePath)
	if err != nil {
		return err
	}
	if clean == "" || clean == "." || clean == ".." || clean == "content" {
		return errors.New("refusing to delete /content root")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := c.runtimeHTTPRequest(reqCtx, sess, http.MethodDelete, quoteContentsPath(clean), nil, nil)
	if err != nil {
		return err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("remote path not found: /%s", clean)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("delete /%s failed (HTTP %d): %s", clean, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
