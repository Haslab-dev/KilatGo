package storage

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// S3Config configures an S3-compatible object storage client (AWS S3, Cloudflare R2, MinIO).
type S3Config struct {
	Endpoint        string
	Region          string
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	UsePathStyle    bool
	HTTPClient      *http.Client
}

// S3Storage implements Storage using pure Go AWS SigV4 signing.
type S3Storage struct {
	cfg S3Config
	now func() time.Time
}

var _ Storage = (*S3Storage)(nil)

// NewS3Storage creates a new S3Storage client.
func NewS3Storage(cfg S3Config) *S3Storage {
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &S3Storage{cfg: cfg, now: func() time.Time { return time.Now().UTC() }}
}

func (s *S3Storage) objectURL(key string) (string, string, error) {
	base, err := url.Parse(strings.TrimRight(s.cfg.Endpoint, "/"))
	if err != nil {
		return "", "", err
	}
	cleanKey := strings.TrimLeft(key, "/")
	if s.cfg.UsePathStyle {
		base.Path = strings.TrimRight(base.Path, "/") + "/" + s.cfg.Bucket + "/" + cleanKey
	} else {
		base.Host = s.cfg.Bucket + "." + base.Host
		base.Path = strings.TrimRight(base.Path, "/") + "/" + cleanKey
	}
	return base.String(), base.Host, nil
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (s *S3Storage) signingKey(dateStamp string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+s.cfg.SecretAccessKey), dateStamp)
	kRegion := hmacSHA256(kDate, s.cfg.Region)
	kService := hmacSHA256(kRegion, "s3")
	return hmacSHA256(kService, "aws4_request")
}

func canonicalURIPath(p string) string {
	if p == "" {
		return "/"
	}
	segs := strings.Split(p, "/")
	for i, seg := range segs {
		segs[i] = awsURIEscape(seg)
	}
	return strings.Join(segs, "/")
}

func awsURIEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func canonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vals := append([]string(nil), q[k]...)
		sort.Strings(vals)
		ek := awsURIEscape(k)
		for _, v := range vals {
			parts = append(parts, ek+"="+awsURIEscape(v))
		}
	}
	return strings.Join(parts, "&")
}

func (s *S3Storage) signRequest(req *http.Request, payloadHash string) {
	now := s.now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")

	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)
	if s.cfg.SessionToken != "" {
		req.Header.Set("x-amz-security-token", s.cfg.SessionToken)
	}
	if req.Header.Get("Host") == "" {
		req.Header.Set("Host", req.URL.Host)
	}

	hdrNames := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	if req.Header.Get("Content-Type") != "" {
		hdrNames = append(hdrNames, "content-type")
	}
	if s.cfg.SessionToken != "" {
		hdrNames = append(hdrNames, "x-amz-security-token")
	}
	sort.Strings(hdrNames)

	var canonHdrs strings.Builder
	for _, h := range hdrNames {
		var val string
		if h == "host" {
			val = req.URL.Host
		} else {
			val = strings.TrimSpace(req.Header.Get(h))
		}
		canonHdrs.WriteString(h)
		canonHdrs.WriteByte(':')
		canonHdrs.WriteString(val)
		canonHdrs.WriteByte('\n')
	}
	signedHeaders := strings.Join(hdrNames, ";")

	canonReq := strings.Join([]string{
		req.Method,
		canonicalURIPath(req.URL.Path),
		canonicalQuery(req.URL.Query()),
		canonHdrs.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, s.cfg.Region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonReq)),
	}, "\n")

	sig := hex.EncodeToString(hmacSHA256(s.signingKey(dateStamp), stringToSign))
	authz := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.cfg.AccessKeyID, scope, signedHeaders, sig)
	req.Header.Set("Authorization", authz)
}

// Put uploads an object to S3-compatible storage using AWS SigV4.
func (s *S3Storage) Put(ctx context.Context, key string, data []byte, contentType string) error {
	rawURL, _, err := s.objectURL(key)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, rawURL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.ContentLength = int64(len(data))
	s.signRequest(req, sha256Hex(data))

	resp, err := s.cfg.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("storage/s3: PUT %s failed (%d): %s", key, resp.StatusCode, string(body))
	}
	return nil
}

// Get downloads an object from S3-compatible storage.
func (s *S3Storage) Get(ctx context.Context, key string) ([]byte, error) {
	rawURL, _, err := s.objectURL(key)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	s.signRequest(req, sha256Hex(nil))

	resp, err := s.cfg.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("storage/s3: GET %s failed (%d)", key, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

// Delete removes an object from S3-compatible storage.
func (s *S3Storage) Delete(ctx context.Context, key string) error {
	rawURL, _, err := s.objectURL(key)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, rawURL, nil)
	if err != nil {
		return err
	}
	s.signRequest(req, sha256Hex(nil))

	resp, err := s.cfg.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("storage/s3: DELETE %s failed (%d)", key, resp.StatusCode)
	}
	return nil
}

// Head retrieves object metadata without downloading the body.
func (s *S3Storage) Head(ctx context.Context, key string) (ObjectInfo, error) {
	rawURL, _, err := s.objectURL(key)
	if err != nil {
		return ObjectInfo{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return ObjectInfo{}, err
	}
	s.signRequest(req, sha256Hex(nil))

	resp, err := s.cfg.HTTPClient.Do(req)
	if err != nil {
		return ObjectInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ObjectInfo{}, ErrNotFound
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ObjectInfo{}, fmt.Errorf("storage/s3: HEAD %s failed (%d)", key, resp.StatusCode)
	}
	var lastMod time.Time
	if lm := resp.Header.Get("Last-Modified"); lm != "" {
		lastMod, _ = http.ParseTime(lm)
	}
	return ObjectInfo{
		Key:          key,
		Size:         resp.ContentLength,
		ContentType:  resp.Header.Get("Content-Type"),
		ETag:         strings.Trim(resp.Header.Get("ETag"), `"`),
		LastModified: lastMod,
	}, nil
}

// PresignURL generates an AWS SigV4 presigned URL for method, key, and expiry duration.
func (s *S3Storage) PresignURL(ctx context.Context, method, key string, expiry time.Duration) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if method == "" {
		method = http.MethodGet
	}
	rawURL, host, err := s.objectURL(key)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}

	now := s.now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, s.cfg.Region)

	expSec := int64(expiry.Seconds())
	if expSec <= 0 {
		expSec = 900
	}

	q := u.Query()
	q.Set("X-Amz-Algorithm", "AWS4-HMAC-SHA256")
	q.Set("X-Amz-Credential", s.cfg.AccessKeyID+"/"+scope)
	q.Set("X-Amz-Date", amzDate)
	q.Set("X-Amz-Expires", strconv.FormatInt(expSec, 10))
	q.Set("X-Amz-SignedHeaders", "host")
	if s.cfg.SessionToken != "" {
		q.Set("X-Amz-Security-Token", s.cfg.SessionToken)
	}

	canonReq := strings.Join([]string{
		method,
		canonicalURIPath(u.Path),
		canonicalQuery(q),
		"host:" + host + "\n",
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")

	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonReq)),
	}, "\n")

	sig := hex.EncodeToString(hmacSHA256(s.signingKey(dateStamp), stringToSign))
	q.Set("X-Amz-Signature", sig)
	u.RawQuery = q.Encode()
	return u.String(), nil
}
