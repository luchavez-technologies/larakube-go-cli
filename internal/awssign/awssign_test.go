package awssign_test

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/luchavez-technologies/larakube-go-cli/internal/awssign"
)

// The signatures were made by Amazon's own library (botocore, in its command line program).
func TestGet(t *testing.T) {
	t.Parallel()
	key := awssign.Key{ID: "GK0123456789abcdef01234567", Secret: strings.Repeat("0123456789abcdef", 4)}
	for name, test := range map[string]struct {
		address url.URL
		service string
		want    string
	}{
		"storage": {
			url.URL{Scheme: "http", Host: "127.0.0.1:8333", Path: "/web-files-blog", RawQuery: "list-type=2&max-keys=1"},
			"s3",
			"17c164a5e7c3b4b55b30a7854ac9befb1a115361652123987833e47e278e745d",
		},
		"domains": {
			url.URL{Scheme: "https", Host: "route53.amazonaws.com", Path: "/2013-04-01/hostedzone", RawQuery: "marker=Z%2B1"},
			"route53",
			"2e675480712954b41a53912c7be98a71957600c94595a51a7ae32e7e7e1b6f7b",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := key.Get(test.address, "us-east-1", test.service, time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC))
			if !strings.HasPrefix(got, test.address.Scheme+"://"+test.address.Host+test.address.Path+"?") || !strings.HasSuffix(got, "&X-Amz-Signature="+test.want) {
				t.Errorf("address = %s", got)
			}
			if strings.Contains(got, key.Secret) {
				t.Error("the secret is in the address")
			}
		})
	}
}
