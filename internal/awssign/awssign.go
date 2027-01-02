// Package awssign signs addresses the way Amazon asks (version 4). Storage that copies Amazon's reads them too.
package awssign

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"time"
)

// Key is an access key and its secret.
type Key struct{ ID, Secret string }

// Get signs an address to read. It works for a minute, and the secret can't be taken from it.
func (k Key) Get(address url.URL, region, service string, now time.Time) string {
	moment := now.UTC().Format("20060102T150405Z")
	day := moment[:8]
	scope := day + "/" + region + "/" + service + "/aws4_request"
	query := address.Query()
	for name, value := range map[string]string{
		"X-Amz-Algorithm": "AWS4-HMAC-SHA256", "X-Amz-Credential": k.ID + "/" + scope, "X-Amz-Date": moment, "X-Amz-Expires": "60", "X-Amz-SignedHeaders": "host",
	} {
		query.Set(name, value)
	}
	// Nothing is sent along, which storage wants said in another way than the rest of Amazon.
	nothing := "UNSIGNED-PAYLOAD"
	if service != "s3" {
		nothing = sum("")
	}
	request := "GET\n" + address.EscapedPath() + "\n" + query.Encode() + "\nhost:" + address.Host + "\n\nhost\n" + nothing

	signature := []byte("AWS4" + k.Secret)
	for _, part := range []string{day, region, service, "aws4_request", "AWS4-HMAC-SHA256\n" + moment + "\n" + scope + "\n" + sum(request)} {
		mac := hmac.New(sha256.New, signature)
		mac.Write([]byte(part))
		signature = mac.Sum(nil)
	}
	address.RawQuery = query.Encode() + "&X-Amz-Signature=" + hex.EncodeToString(signature)

	return address.String()
}

func sum(text string) string {
	hash := sha256.Sum256([]byte(text))

	return hex.EncodeToString(hash[:])
}
