package commons

import (
	"testing"
	"time"
)

// The expected address was made by this code, after a real SeaweedFS had accepted others it made. It guards
// against a change that would make them wrong.
func TestSign(t *testing.T) {
	t.Parallel()
	key := storageKey{"GK0123456789abcdef01234567", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}
	got := key.sign("127.0.0.1:8333", "web-files-blog", time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC))
	if got != "http://127.0.0.1:8333/web-files-blog?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=GK0123456789abcdef01234567%2F20270102%2Fus-east-1%2Fs3%2Faws4_request"+
		"&X-Amz-Date=20270102T030405Z&X-Amz-Expires=60&X-Amz-SignedHeaders=host&list-type=2&max-keys=1"+
		"&X-Amz-Signature=17c164a5e7c3b4b55b30a7854ac9befb1a115361652123987833e47e278e745d" {
		t.Errorf("address = %s", got)
	}
}
