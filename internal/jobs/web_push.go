package jobs

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Browser notifications, sent the standard way: RFC 8291 encrypts the message
// for one browser, and RFC 8292 signs the request to its push service.
const (
	pushTimeout = 10 * time.Second
	// The push service holds a message this long for a phone that is off.
	pushTTL = 24 * time.Hour
	// pushHostSuffix is Apple's push service. Only Safari shows a message
	// without a service worker, so no other service is accepted, and a
	// submitted address can't point the server anywhere else.
	pushHostSuffix = ".push.apple.com"
)

var (
	errPushGone     = errors.New("the browser no longer accepts notifications")
	errPushRejected = errors.New("the push service refused the notification")
	errPushFailed   = errors.New("the notification could not be sent")
)

func validPushEndpoint(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && len(raw) <= 1024 && parsed.Scheme == "https" && parsed.User == nil && parsed.Port() == "" && parsed.Fragment == "" &&
		strings.HasSuffix(parsed.Hostname(), pushHostSuffix) && parsed.Host == parsed.Hostname()
}

// pushKeys reads the browser's public key and shared secret.
func pushKeys(publicKey, secret string) (*ecdh.PublicKey, []byte, error) {
	rawKey, err := base64.RawURLEncoding.DecodeString(publicKey)
	if err != nil {
		return nil, nil, err
	}
	key, err := ecdh.P256().NewPublicKey(rawKey)
	if err != nil {
		return nil, nil, err
	}
	auth, err := base64.RawURLEncoding.DecodeString(secret)
	if err != nil || len(auth) != 16 {
		return nil, nil, errors.New("invalid push secret")
	}
	return key, auth, nil
}

// encryptPush returns the RFC 8291 message body for one browser.
func encryptPush(plain []byte, browser *ecdh.PublicKey, auth []byte, sender *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	shared, err := sender.ECDH(browser)
	if err != nil {
		return nil, err
	}
	own := sender.PublicKey().Bytes()
	input, err := hkdf.Key(sha256.New, shared, auth, "WebPush: info\x00"+string(browser.Bytes())+string(own), 32)
	if err != nil {
		return nil, err
	}
	key, err := hkdf.Key(sha256.New, input, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, input, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	body := append([]byte{}, salt...)
	body = binary.BigEndian.AppendUint32(body, 4096)
	body = append(append(body, byte(len(own))), own...)
	return aead.Seal(body, nonce, append(plain, 2), nil), nil
}

// pushAuthorization signs who is sending, for one push service.
func pushAuthorization(key *ecdsa.PrivateKey, endpoint, origin string, now time.Time) (string, error) {
	target, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(map[string]any{"aud": target.Scheme + "://" + target.Host, "exp": now.Add(12 * time.Hour).Unix(), "sub": origin})
	if err != nil {
		return "", err
	}
	encode := base64.RawURLEncoding.EncodeToString
	signed := encode([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + encode(claims)
	digest := sha256.Sum256([]byte(signed))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", err
	}
	signature := make([]byte, 64)
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])
	public, err := key.PublicKey.Bytes()
	if err != nil {
		return "", err
	}
	return "vapid t=" + signed + "." + encode(signature) + ", k=" + encode(public), nil
}

// sendPush delivers one message. Its errors never contain the endpoint.
func sendPush(ctx context.Context, client *http.Client, key *ecdsa.PrivateKey, device pushDevice, plain []byte, now time.Time) error {
	if !validPushEndpoint(device.endpoint) {
		return errPushGone
	}
	browser, auth, err := pushKeys(device.publicKey, device.authSecret)
	if err != nil {
		return errPushGone
	}
	sender, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	body, err := encryptPush(plain, browser, auth, sender, salt)
	if err != nil {
		return err
	}
	authorization, err := pushAuthorization(key, device.endpoint, device.origin, now)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, device.endpoint, bytes.NewReader(body))
	if err != nil {
		return errPushFailed
	}
	request.Header.Set("Authorization", authorization)
	request.Header.Set("Content-Encoding", "aes128gcm")
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set("TTL", strconv.Itoa(int(pushTTL.Seconds())))
	request.Header.Set("Urgency", "high")
	response, err := client.Do(request)
	if err != nil {
		return errPushFailed
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	switch code := response.StatusCode; {
	case code >= 200 && code < 300:
		return nil
	case code == http.StatusNotFound || code == http.StatusGone:
		return errPushGone
	case code == http.StatusTooManyRequests || code >= 500:
		return errPushFailed
	default:
		return errPushRejected
	}
}
