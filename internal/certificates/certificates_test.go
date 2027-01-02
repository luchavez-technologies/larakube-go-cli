package certificates_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/luchavez-technologies/larakube-go-cli/internal/certificates"
)

// internet answers requests by the start of their address, and fails for any other.
type internet map[string]string

func (i internet) RoundTrip(request *http.Request) (*http.Response, error) {
	address := request.URL.String()
	for start, text := range i {
		if !strings.HasPrefix(address, start) {
			continue
		}
		status := http.StatusOK
		if text == "refused" {
			status = http.StatusForbidden
		}

		return &http.Response{
			StatusCode: status, Status: http.StatusText(status), Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(text)), Request: request,
		}, nil
	}

	return nil, errors.New("no route to " + address)
}

func login(provider string, values map[string]string) *corev1.Secret {
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "traefik-acme-" + provider, Namespace: "traefik"}, Data: map[string][]byte{}}
	for key, value := range values {
		secret.Data[key] = []byte(value)
	}

	return secret
}

func router(args ...string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "traefik", Namespace: "traefik"},
		Spec:       appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Args: args}}}}},
	}
}

func route(host, method string) *networkingv1.Ingress {
	return &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "blog", Namespace: "apps", Annotations: map[string]string{"traefik.ingress.kubernetes.io/router.tls.certresolver": method}},
		Spec:       networkingv1.IngressSpec{Rules: []networkingv1.IngressRule{{Host: host}}},
	}
}

const cloudflarePages = "https://api.cloudflare.com/client/v4/zones?per_page=50&page="

func TestMethod(t *testing.T) {
	t.Parallel()
	both := router("--certificatesresolvers.letsencrypt.acme.dnschallenge=true", "--certificatesresolvers.letsencrypt-http.acme.httpchallenge=true")
	old := router("--certificatesresolvers.letsencrypt.acme.dnschallenge=true")
	account := login("cloudflare", map[string]string{"token": "t"})
	domains := internet{
		cloudflarePages + "1": `{"success":true,"result":[{"name":"example.org"}],"result_info":{"total_pages":2}}`,
		cloudflarePages + "2": `{"success":true,"result":[{"name":"Example.com"}],"result_info":{"total_pages":2}}`,
	}
	for name, test := range map[string]struct {
		objects   []runtime.Object
		web       internet
		addresses []string
		installed bool
		want      string
		err       error
	}{
		"no DNS account":                     {[]runtime.Object{both}, nil, []string{"blog.example.net"}, false, "letsencrypt", nil},
		"no address":                         {[]runtime.Object{both, account}, nil, nil, false, "letsencrypt", nil},
		"all in the account":                 {[]runtime.Object{both, account}, domains, []string{"Blog.example.com", "example.org"}, false, "letsencrypt", nil},
		"one outside":                        {[]runtime.Object{both, account}, domains, []string{"blog.example.com", "blog.example.net"}, false, "letsencrypt-http", nil},
		"one that only ends the same":        {[]runtime.Object{both, account}, domains, []string{"notexample.com"}, false, "letsencrypt-http", nil},
		"outside, old router":                {[]runtime.Object{old, account}, domains, []string{"blog.example.net"}, false, "", certificates.ErrRouterTooOld},
		"outside, old router, there already": {[]runtime.Object{old, account}, domains, []string{"blog.example.net"}, true, "letsencrypt", nil},
		"the account can't be read":          {[]runtime.Object{both, account, route("blog.example.net", "letsencrypt-http")}, internet{cloudflarePages: "refused"}, []string{"blog.example.net"}, true, "letsencrypt-http", nil},
		"the second page can't be read":      {[]runtime.Object{both, account}, internet{cloudflarePages + "1": domains[cloudflarePages+"1"]}, []string{"blog.example.com"}, false, "letsencrypt", nil},
		"can't be read, and nothing there":   {[]runtime.Object{both, account, route("other.example.net", "letsencrypt-http")}, nil, []string{"blog.example.net"}, false, "letsencrypt", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := certificates.Server{Client: fake.NewClientset(test.objects...), HTTP: &http.Client{Transport: test.web}}
			got, err := server.Method(t.Context(), test.addresses, test.installed)
			if got != test.want || !errors.Is(err, test.err) {
				t.Errorf("method = %q, err = %v, want %q and %v", got, err, test.want, test.err)
			}
		})
	}
}

func TestOtherProviders(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	account, err := json.Marshal(map[string]string{
		"client_email": "dns@example.com", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
	})
	if err != nil {
		t.Fatal(err)
	}
	amazon := "https://route53.amazonaws.com/2013-04-01/hostedzone?X-Amz-Algorithm="
	zones := "https://dns.googleapis.com/dns/v1/projects/mine/managedZones"
	for name, test := range map[string]struct {
		login *corev1.Secret
		web   internet
	}{
		"Amazon": {login("route53", map[string]string{"access_key_id": "a", "secret_access_key": "b", "region": "eu-west-1"}), internet{
			amazon: `<?xml version="1.0"?><ListHostedZonesResponse xmlns="https://route53.amazonaws.com/doc/2013-04-01/"><HostedZones>
				<HostedZone><Name>example.com.</Name><Config><PrivateZone>false</PrivateZone></Config></HostedZone>
				<HostedZone><Name>example.net.</Name><Config><PrivateZone>true</PrivateZone></Config></HostedZone></HostedZones><IsTruncated>false</IsTruncated></ListHostedZonesResponse>`,
		}},
		"Google": {login("google", map[string]string{"credentials.json": string(account), "project_id": "mine"}), internet{
			"https://oauth2.googleapis.com/token": `{"access_token":"t","token_type":"Bearer","expires_in":3600}`,
			zones:                                 `{"managedZones":[{"dnsName":"example.com.","visibility":"public"},{"dnsName":"example.net.","visibility":"private"}]}`,
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := certificates.Server{Client: fake.NewClientset(test.login, router("--certificatesresolvers.letsencrypt-http.acme.email=a")), HTTP: &http.Client{Transport: test.web}}
			for address, want := range map[string]string{"blog.example.com": "letsencrypt", "blog.example.net": "letsencrypt-http"} {
				if got, err := server.Method(t.Context(), []string{address}, false); err != nil || got != want {
					t.Errorf("%s: method = %q, err = %v, want %q", address, got, err, want)
				}
			}
		})
	}
}
