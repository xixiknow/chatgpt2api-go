package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/repository"
)

const backupEncMagic = "C2ABAK1\x00"

type BackupService struct {
	repo   *repository.Repository
	config *config.Config
	mu     sync.Mutex
	state  BackupState
}

type BackupState struct {
	Running    bool   `json:"running"`
	LastRunAt  string `json:"last_run_at"`
	LastStatus string `json:"last_status"`
	LastObject string `json:"last_object"`
	LastError  string `json:"last_error"`
	LastSize   int64  `json:"last_size"`
}

type BackupObject struct {
	Key          string `json:"key"`
	Size         int64  `json:"size"`
	LastModified string `json:"last_modified"`
	Encrypted    bool   `json:"encrypted"`
}

func NewBackupService(repo *repository.Repository, cfg *config.Config) *BackupService {
	s := &BackupService{repo: repo, config: cfg}
	s.loadState()
	return s
}

func (s *BackupService) State() BackupState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *BackupService) statePath() string {
	return filepath.Join("data", "backup_state.json")
}

func (s *BackupService) loadState() {
	data, err := os.ReadFile(s.statePath())
	if err == nil {
		_ = json.Unmarshal(data, &s.state)
		s.state.Running = false
	}
}

func (s *BackupService) saveStateLocked() {
	_ = os.MkdirAll("data", 0755)
	data, _ := json.MarshalIndent(s.state, "", "  ")
	_ = os.WriteFile(s.statePath(), data, 0600)
}

func (s *BackupService) StartScheduler(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cfg := s.config.Backup
				if !cfg.Enabled || cfg.Bucket == "" || cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
					continue
				}
				interval := time.Duration(max(5, cfg.IntervalMinutes)) * time.Minute
				st := s.State()
				if st.Running {
					continue
				}
				if st.LastRunAt != "" {
					if last, err := time.Parse(time.RFC3339, st.LastRunAt); err == nil && time.Since(last) < interval {
						continue
					}
				}
				_, _ = s.Run(ctx)
			}
		}
	}()
}

func (s *BackupService) r2Endpoint(cfg config.BackupSettings) (string, error) {
	if strings.TrimSpace(cfg.Endpoint) != "" {
		return strings.TrimSuffix(strings.TrimSpace(cfg.Endpoint), "/"), nil
	}
	if strings.TrimSpace(cfg.AccountID) == "" {
		return "", errors.New("请配置 Cloudflare Account ID 或自定义 S3 Endpoint")
	}
	return fmt.Sprintf("https://%s.r2.cloudflarestorage.com", strings.TrimSpace(cfg.AccountID)), nil
}

func (s *BackupService) s3Request(ctx context.Context, method string, bucket string, key string, query url.Values, body []byte, contentType string) (*http.Response, error) {
	cfg := s.config.Backup
	if strings.TrimSpace(cfg.AccessKeyID) == "" || strings.TrimSpace(cfg.SecretAccessKey) == "" || strings.TrimSpace(bucket) == "" {
		return nil, errors.New("请先完整配置 R2 Bucket、Access Key ID 和 Secret Access Key")
	}
	base, err := s.r2Endpoint(cfg)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	canonicalURI := "/" + url.PathEscape(bucket)
	if key != "" {
		segments := strings.Split(strings.TrimPrefix(key, "/"), "/")
		for i, seg := range segments {
			segments[i] = url.PathEscape(seg)
		}
		canonicalURI += "/" + strings.Join(segments, "/")
	}
	u.RawPath = canonicalURI
	u.Path, _ = url.PathUnescape(canonicalURI)
	canonicalQuery := ""
	if len(query) > 0 {
		canonicalQuery = encodeCanonicalQuery(query)
		u.RawQuery = canonicalQuery
	}

	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	payloadSum := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(payloadSum[:])

	host := u.Host
	canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n", host, payloadHash, amzDate)
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"
	canonicalRequest := strings.Join([]string{method, canonicalURI, canonicalQuery, canonicalHeaders, signedHeaders, payloadHash}, "\n")
	reqHash := sha256.Sum256([]byte(canonicalRequest))
	scope := dateStamp + "/auto/s3/aws4_request"
	stringToSign := strings.Join([]string{"AWS4-HMAC-SHA256", amzDate, scope, hex.EncodeToString(reqHash[:])}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+cfg.SecretAccessKey), dateStamp)
	kRegion := hmacSHA256(kDate, "auto")
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	authHeader := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", cfg.AccessKeyID, scope, signedHeaders, signature)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Host", host)
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("Authorization", authHeader)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	client := &http.Client{Timeout: 120 * time.Second}
	return client.Do(req)
}

func (s *BackupService) Test(ctx context.Context) map[string]any {
	started := time.Now()
	resp, err := s.s3Request(ctx, http.MethodGet, s.config.Backup.Bucket, "", url.Values{"list-type": {"2"}, "max-keys": {"1"}}, nil, "")
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error(), "latency_ms": time.Since(started).Milliseconds()}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return map[string]any{"ok": false, "status": resp.StatusCode, "error": fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw))), "latency_ms": time.Since(started).Milliseconds()}
	}
	return map[string]any{"ok": true, "status": resp.StatusCode, "latency_ms": time.Since(started).Milliseconds()}
}

func (s *BackupService) List(ctx context.Context) ([]BackupObject, error) {
	cfg := s.config.Backup
	query := url.Values{"list-type": {"2"}, "max-keys": {"100"}}
	if prefix := strings.Trim(strings.TrimSpace(cfg.Prefix), "/"); prefix != "" {
		query.Set("prefix", prefix+"/")
	}
	resp, err := s.s3Request(ctx, http.MethodGet, cfg.Bucket, "", query, nil, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("列举备份失败: HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		Contents []struct {
			Key          string `xml:"Key"`
			Size         int64  `xml:"Size"`
			LastModified string `xml:"LastModified"`
		} `xml:"Contents"`
	}
	if err := xml.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	items := make([]BackupObject, 0, len(parsed.Contents))
	for _, c := range parsed.Contents {
		items = append(items, BackupObject{
			Key:          c.Key,
			Size:         c.Size,
			LastModified: c.LastModified,
			Encrypted:    strings.HasSuffix(c.Key, ".enc"),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].LastModified > items[j].LastModified })
	return items, nil
}

func (s *BackupService) Run(ctx context.Context) (BackupState, error) {
	s.mu.Lock()
	if s.state.Running {
		st := s.state
		s.mu.Unlock()
		return st, errors.New("已有备份任务正在运行")
	}
	s.state.Running = true
	s.state.LastError = ""
	s.saveStateLocked()
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		s.state.Running = false
		s.saveStateLocked()
		s.mu.Unlock()
	}()

	cfg := s.config.Backup
	archiveBytes, err := s.buildArchive(ctx, cfg.Include)
	if err != nil {
		return s.finishError(err)
	}
	ext := ".tar.gz"
	if cfg.Encrypt {
		if strings.TrimSpace(cfg.Passphrase) == "" {
			return s.finishError(errors.New("启用备份加密时必须设置加密口令"))
		}
		archiveBytes, err = encryptBackup(archiveBytes, cfg.Passphrase)
		if err != nil {
			return s.finishError(err)
		}
		ext = ".tar.gz.enc"
	}

	prefix := strings.Trim(strings.TrimSpace(cfg.Prefix), "/")
	filename := fmt.Sprintf("chatgpt2api-backup-%s%s", time.Now().UTC().Format("20060102-150405"), ext)
	key := filename
	if prefix != "" {
		key = prefix + "/" + filename
	}
	resp, err := s.s3Request(ctx, http.MethodPut, cfg.Bucket, key, nil, archiveBytes, "application/octet-stream")
	if err != nil {
		return s.finishError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return s.finishError(fmt.Errorf("上传 R2 失败: HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(raw))))
	}

	if cfg.RotationKeep > 0 {
		if list, err := s.List(ctx); err == nil && len(list) > cfg.RotationKeep {
			for _, old := range list[cfg.RotationKeep:] {
				_ = s.Delete(ctx, old.Key)
			}
		}
	}

	s.mu.Lock()
	s.state.LastRunAt = time.Now().UTC().Format(time.RFC3339)
	s.state.LastStatus = "success"
	s.state.LastObject = key
	s.state.LastSize = int64(len(archiveBytes))
	s.state.LastError = ""
	s.saveStateLocked()
	st := s.state
	s.mu.Unlock()
	return st, nil
}

func (s *BackupService) finishError(err error) (BackupState, error) {
	s.mu.Lock()
	s.state.LastRunAt = time.Now().UTC().Format(time.RFC3339)
	s.state.LastStatus = "failed"
	s.state.LastError = err.Error()
	s.saveStateLocked()
	st := s.state
	s.mu.Unlock()
	return st, err
}

func (s *BackupService) Delete(ctx context.Context, key string) error {
	resp, err := s.s3Request(ctx, http.MethodDelete, s.config.Backup.Bucket, key, nil, nil, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("删除远程备份失败: HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func (s *BackupService) Download(ctx context.Context, key string) ([]byte, string, error) {
	resp, err := s.s3Request(ctx, http.MethodGet, s.config.Backup.Bucket, key, nil, nil, "")
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("下载备份失败: HTTP %d", resp.StatusCode)
	}
	name := filepath.Base(key)
	if strings.HasSuffix(key, ".enc") && s.config.Backup.Passphrase != "" {
		if plain, decErr := decryptBackup(raw, s.config.Backup.Passphrase); decErr == nil {
			raw = plain
			name = strings.TrimSuffix(name, ".enc")
		}
	}
	return raw, name, nil
}

func (s *BackupService) Detail(ctx context.Context, key string) (map[string]any, error) {
	raw, _, err := s.Download(ctx, key)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("无法解压备份包（如果是加密备份，请确认当前加密口令正确）")
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	files := []map[string]any{}
	var metadata map[string]any
	snapshots := map[string]int{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, 64<<20))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		files = append(files, map[string]any{
			"name":   hdr.Name,
			"size":   hdr.Size,
			"sha256": hex.EncodeToString(sum[:8]),
		})
		if hdr.Name == "backup-metadata.json" {
			_ = json.Unmarshal(data, &metadata)
		} else if strings.HasPrefix(hdr.Name, "snapshots/") && strings.HasSuffix(hdr.Name, ".json") {
			var arr []any
			if json.Unmarshal(data, &arr) == nil {
				snapshots[strings.TrimSuffix(filepath.Base(hdr.Name), ".json")] = len(arr)
			}
		}
	}
	return map[string]any{
		"key":       key,
		"size":      len(raw),
		"metadata":  metadata,
		"snapshots": snapshots,
		"files":     files,
	}, nil
}

func (s *BackupService) buildArchive(ctx context.Context, inc config.BackupIncludeSettings) ([]byte, error) {
	buf := bytes.NewBuffer(nil)
	gz := gzip.NewWriter(buf)
	tw := tar.NewWriter(gz)

	addBytes := func(name string, data []byte) error {
		hdr := &tar.Header{
			Name:    filepath.ToSlash(name),
			Mode:    0644,
			Size:    int64(len(data)),
			ModTime: time.Now().UTC(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}

	included := []string{}
	if inc.Config {
		if data, err := os.ReadFile("config.yaml"); err == nil {
			_ = addBytes("config.yaml", data)
			included = append(included, "config")
		}
		if data, err := os.ReadFile(filepath.Join("data", "register.json")); err == nil {
			_ = addBytes("data/register.json", data)
		}
	}
	if inc.Accounts {
		if items, err := s.repo.Accounts(ctx); err == nil {
			if data, err := json.MarshalIndent(items, "", "  "); err == nil {
				_ = addBytes("snapshots/accounts.json", data)
				included = append(included, "accounts")
			}
		}
	}
	if inc.APIKeys {
		if items, err := s.repo.APIKeys(ctx, "user"); err == nil {
			if data, err := json.MarshalIndent(items, "", "  "); err == nil {
				_ = addBytes("snapshots/api_keys.json", data)
				included = append(included, "api_keys")
			}
		}
	}
	if inc.Conversations {
		if items, err := s.repo.AllConversations(ctx); err == nil {
			if data, err := json.MarshalIndent(items, "", "  "); err == nil {
				_ = addBytes("snapshots/conversations.json", data)
				included = append(included, "conversations")
			}
		}
	}
	if inc.Gallery {
		if items, err := s.repo.AllGalleryItems(ctx); err == nil {
			if data, err := json.MarshalIndent(items, "", "  "); err == nil {
				_ = addBytes("snapshots/gallery.json", data)
				included = append(included, "gallery")
			}
		}
	}
	if inc.CDKs {
		if items, err := s.repo.AllCDKs(ctx); err == nil {
			if data, err := json.MarshalIndent(items, "", "  "); err == nil {
				_ = addBytes("snapshots/cdks.json", data)
				included = append(included, "cdks")
			}
		}
	}
	if inc.Logs {
		if items, _, err := s.repo.LogsFiltered(ctx, repository.LogFilter{}, 1, 1000); err == nil {
			if data, err := json.MarshalIndent(items, "", "  "); err == nil {
				_ = addBytes("snapshots/logs.json", data)
				included = append(included, "logs")
			}
		}
	}
	if inc.Images {
		root := filepath.Join("data", "images")
		_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || strings.HasSuffix(info.Name(), "_thumbnail.png") {
				return nil
			}
			rel, _ := filepath.Rel("data", path)
			if data, readErr := os.ReadFile(path); readErr == nil {
				_ = addBytes(filepath.ToSlash(rel), data)
			}
			return nil
		})
		included = append(included, "images")
	}

	meta, _ := json.MarshalIndent(map[string]any{
		"version":    s.config.Version,
		"created_at": time.Now().UTC().Format(time.RFC3339),
		"included":   included,
	}, "", "  ")
	if err := addBytes("backup-metadata.json", meta); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func deriveBackupKey(passphrase string, salt []byte) []byte {
	key := sha256.Sum256(append([]byte(passphrase), salt...))
	for range 10000 {
		key = sha256.Sum256(append(key[:], salt...))
	}
	return key[:]
}

func encryptBackup(plain []byte, passphrase string) ([]byte, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(deriveBackupKey(passphrase, salt))
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	ciphertext := gcm.Seal(nil, nonce, plain, nil)
	out := make([]byte, 0, len(backupEncMagic)+len(salt)+len(nonce)+len(ciphertext))
	out = append(out, []byte(backupEncMagic)...)
	out = append(out, salt...)
	out = append(out, nonce...)
	out = append(out, ciphertext...)
	return out, nil
}

func decryptBackup(raw []byte, passphrase string) ([]byte, error) {
	if len(raw) < len(backupEncMagic)+16+12 || string(raw[:len(backupEncMagic)]) != backupEncMagic {
		return nil, errors.New("无效的加密备份格式")
	}
	offset := len(backupEncMagic)
	salt := raw[offset : offset+16]
	offset += 16
	block, err := aes.NewCipher(deriveBackupKey(passphrase, salt))
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := raw[offset : offset+gcm.NonceSize()]
	offset += gcm.NonceSize()
	return gcm.Open(nil, nonce, raw[offset:], nil)
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func encodeCanonicalQuery(values url.Values) string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		vals := append([]string(nil), values[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
		}
	}
	return strings.Join(parts, "&")
}
