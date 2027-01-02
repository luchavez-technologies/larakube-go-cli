package certificates

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/endpoints"
	"golang.org/x/oauth2/jwt"

	"github.com/luchavez-technologies/larakube-go-cli/internal/awssign"
)

const (
	// A list this long is not one of domains.
	longestAnswer = 10 << 20
	mostPages     = 100
)

// provider is a company that runs DNS, the Secret with the router's login there, and how to list its domains.
type provider struct {
	label, secret string
	domains       func(ctx context.Context, client *http.Client, login map[string][]byte) ([]string, error)
}

// providers is in the order the LaraKube CLI looks for them.
func providers() []provider {
	return []provider{
		{"Cloudflare", "traefik-acme-cloudflare", cloudflare},
		{"Amazon Route 53", "traefik-acme-route53", route53},
		{"Google Cloud DNS", "traefik-acme-google", google},
	}
}

func cloudflare(ctx context.Context, client *http.Client, login map[string][]byte) ([]string, error) {
	var names []string
	for page := 1; page <= mostPages; page++ {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.cloudflare.com/client/v4/zones?per_page=50&page="+strconv.Itoa(page), nil)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Authorization", "Bearer "+string(login["token"]))
		var answer struct {
			Success bool
			Result  []struct{ Name string }
			Info    struct {
				Pages int `json:"total_pages"`
			} `json:"result_info"`
		}
		if err := ask(client, request, json.Unmarshal, &answer); err != nil {
			return nil, err
		}
		if !answer.Success {
			return nil, errors.New("the domains at Cloudflare can't be listed with this login")
		}
		for _, zone := range answer.Result {
			names = append(names, zone.Name)
		}
		if page >= answer.Info.Pages {
			break
		}
	}

	return names, nil
}

func route53(ctx context.Context, client *http.Client, login map[string][]byte) ([]string, error) {
	key := awssign.Key{ID: string(login["access_key_id"]), Secret: string(login["secret_access_key"])}
	address := url.URL{Scheme: "https", Host: "route53.amazonaws.com", Path: "/2013-04-01/hostedzone"}
	var names []string
	for range mostPages {
		// Amazon runs this service in one place for the whole world.
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, key.Get(address, "us-east-1", "route53", time.Now()), nil)
		if err != nil {
			return nil, err
		}
		var answer struct {
			Zones []struct {
				Name    string `xml:"Name"`
				Private bool   `xml:"Config>PrivateZone"`
			} `xml:"HostedZones>HostedZone"`
			More bool   `xml:"IsTruncated"`
			Next string `xml:"NextMarker"`
		}
		if err := ask(client, request, xml.Unmarshal, &answer); err != nil {
			return nil, err
		}
		for _, zone := range answer.Zones {
			// The world can't see a private one, so nothing can be proved with it.
			if !zone.Private {
				names = append(names, zone.Name)
			}
		}
		if !answer.More {
			break
		}
		address.RawQuery = url.Values{"marker": {answer.Next}}.Encode()
	}

	return names, nil
}

func google(ctx context.Context, client *http.Client, login map[string][]byte) ([]string, error) {
	var account struct {
		Email string `json:"client_email"`
		Key   string `json:"private_key"`
		KeyID string `json:"private_key_id"`
	}
	if err := json.Unmarshal(login["credentials.json"], &account); err != nil || account.Key == "" {
		return nil, errors.New("the login for Google is not that of a service account")
	}
	config := jwt.Config{
		Email: account.Email, PrivateKey: []byte(account.Key), PrivateKeyID: account.KeyID,
		Scopes: []string{"https://www.googleapis.com/auth/ndev.clouddns.readonly"}, TokenURL: endpoints.Google.TokenURL,
	}
	signedIn := config.Client(context.WithValue(ctx, oauth2.HTTPClient, client))

	var names []string
	next := ""
	for range mostPages {
		address := "https://dns.googleapis.com/dns/v1/projects/" + url.PathEscape(string(login["project_id"])) + "/managedZones"
		if next != "" {
			address += "?" + url.Values{"pageToken": {next}}.Encode()
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return nil, err
		}
		var answer struct {
			Zones []struct{ DNSName, Visibility string } `json:"managedZones"`
			Next  string                                 `json:"nextPageToken"`
		}
		if err := ask(signedIn, request, json.Unmarshal, &answer); err != nil {
			return nil, err
		}
		for _, zone := range answer.Zones {
			if zone.Visibility != "private" {
				names = append(names, zone.DNSName)
			}
		}
		if next = answer.Next; next == "" {
			break
		}
	}

	return names, nil
}

// ask leaves the address out of its errors, because a signed one is as good as a login for a minute.
func ask(client *http.Client, request *http.Request, decode func([]byte, any) error, into any) error {
	host := request.URL.Host
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("%s can't be reached", host)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", host, response.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, longestAnswer))
	if err != nil {
		return fmt.Errorf("read the answer of %s: %w", host, err)
	}
	if err := decode(raw, into); err != nil {
		return fmt.Errorf("read the answer of %s: %w", host, err)
	}

	return nil
}
