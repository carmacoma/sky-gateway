package main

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
	"strings"
	"time"
)

// s3Store puts objects into an S3-compatible store (the RustFS deployment, assets/docker-compose.yml) with a signed PUT, using only the standard library like the
// rest of the gateway. It does nothing else: the recording's upload (record.go) is its only user. It is the graphics server's server/s3put.go, copied: the two are
// separate modules and deployments, and the gateway imports nothing. Path-style addresses (endpoint/bucket/key), which RustFS and MinIO serve; the bucket has to
// exist already (npm run assets:upload -- <folder> --init makes it).
type s3Store struct {
	endpoint, bucket, region, accessKey, secretKey string
	hc                                             *http.Client
	now                                            func() time.Time
}

// newS3Store is nil unless the endpoint, bucket and both keys are set (S3_ENDPOINT, S3_BUCKET, S3_ACCESS_KEY, S3_SECRET_KEY: the same names as the graphics
// server and the upload script).
func newS3Store(endpoint, bucket, region, accessKey, secretKey string) *s3Store {
	if endpoint == "" || bucket == "" || accessKey == "" || secretKey == "" {
		return nil
	}
	return &s3Store{
		endpoint:  strings.TrimRight(endpoint, "/"),
		bucket:    bucket,
		region:    region,
		accessKey: accessKey,
		secretKey: secretKey,
		hc:        &http.Client{Timeout: 30 * time.Second},
		now:       time.Now,
	}
}

func (s *s3Store) put(ctx context.Context, key string, body []byte, contentType string) error {
	u, err := url.Parse(s.endpoint + "/" + s.bucket + "/" + key)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(body)
	payload := hex.EncodeToString(sum[:])
	t := s.now().UTC()
	headers := map[string]string{
		"host":                 u.Host,
		"x-amz-content-sha256": payload,
		"x-amz-date":           t.Format("20060102T150405Z"),
	}
	auth := signV4("PUT", u.EscapedPath(), headers, payload, s.accessKey, s.secretKey, s.region, "s3", t)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("x-amz-content-sha256", payload)
	req.Header.Set("x-amz-date", headers["x-amz-date"])
	req.Header.Set("Authorization", auth)
	res, err := s.hc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 300))
		return fmt.Errorf("S3 PUT %s: %s: %s", key, res.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// signV4 returns the Authorization header value of an AWS Signature Version 4 request with no query string. headers are all signed (lower-case names).
func signV4(method, escapedPath string, headers map[string]string, payloadHash, accessKey, secretKey, region, service string, t time.Time) string {
	names := make([]string, 0, len(headers))
	for n := range headers {
		names = append(names, n)
	}
	sort.Strings(names)
	var canonHeaders strings.Builder
	for _, n := range names {
		canonHeaders.WriteString(n + ":" + strings.TrimSpace(headers[n]) + "\n")
	}
	signed := strings.Join(names, ";")
	canonical := strings.Join([]string{method, escapedPath, "", canonHeaders.String(), signed, payloadHash}, "\n")
	day := t.UTC().Format("20060102")
	scope := day + "/" + region + "/" + service + "/aws4_request"
	ch := sha256.Sum256([]byte(canonical))
	toSign := "AWS4-HMAC-SHA256\n" + t.UTC().Format("20060102T150405Z") + "\n" + scope + "\n" + hex.EncodeToString(ch[:])
	k := hmacSHA256([]byte("AWS4"+secretKey), day)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, service)
	k = hmacSHA256(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(k, toSign))
	return fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s", accessKey, scope, signed, sig)
}
