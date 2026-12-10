package manteq

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"strings"
	"time"
)

func isASCIIDigits(s string) bool {
	if len(s) == 0 || len(s) > 12 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func VerifyWebhook(rawBody []byte, webhookID, timestamp, signatureHeader, secret string, now time.Time) bool {
	return VerifyWebhookWithTolerance(rawBody, webhookID, timestamp, signatureHeader, secret, now, 300)
}

func VerifyWebhookWithTolerance(rawBody []byte, webhookID, timestamp, signatureHeader, secret string, now time.Time, toleranceSeconds int64) bool {
	if toleranceSeconds <= 0 || webhookID == "" || !isASCIIDigits(timestamp) || signatureHeader == "" || secret == "" {
		return false
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	cur := now.Unix()
	if cur-ts > toleranceSeconds || ts-cur > toleranceSeconds {
		return false
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil || len(key) == 0 {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(webhookID + "." + timestamp + "."))
	mac.Write(rawBody)
	expected := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	parts := strings.Fields(signatureHeader)
	if len(parts) > 20 {
		parts = parts[:20]
	}
	for _, part := range parts {
		pieces := strings.Split(part, ",")
		if len(pieces) != 2 || pieces[0] != "v1" || pieces[1] == "" {
			continue
		}
		if hmac.Equal([]byte(expected), []byte(pieces[1])) {
			return true
		}
	}
	return false
}
