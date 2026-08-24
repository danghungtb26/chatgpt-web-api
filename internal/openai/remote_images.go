package openai

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

// remoteImageClient is shared across fetches: the SSRF guard runs on every
// dial and every redirect regardless, so pooling connections only saves
// repeated DNS/TLS handshakes to the same image host.
var remoteImageClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 nil,
		DialContext:           safeImageDialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		MaxIdleConns:          32,
		IdleConnTimeout:       60 * time.Second,
	},
	Timeout: 30 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return errors.New("image URL redirected too many times")
		}
		return validateRemoteImageURL(req.URL.String())
	},
}

func fetchRemoteImage(ctx context.Context, rawURL string, index int) (chatgpt.Attachment, error) {
	if err := validateRemoteImageURL(rawURL); err != nil {
		return chatgpt.Attachment{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return chatgpt.Attachment{}, errors.New("image_url is invalid")
	}
	request.Header.Set("Accept", "image/png,image/jpeg,image/gif,image/webp")
	response, err := remoteImageClient.Do(request)
	if err != nil {
		return chatgpt.Attachment{}, fmt.Errorf("image_url could not be fetched: %w", sanitizeImageFetchError(err))
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return chatgpt.Attachment{}, fmt.Errorf("image_url returned HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (20<<20)+1))
	if err != nil || len(data) == 0 || len(data) > 20<<20 {
		return chatgpt.Attachment{}, errors.New("remote image must be between 1 byte and 20 MiB")
	}
	mimeType := http.DetectContentType(data)
	extension := imageMIMEs[mimeType]
	if extension == "" {
		return chatgpt.Attachment{}, fmt.Errorf("remote image has unsupported MIME type %q", mimeType)
	}
	return chatgpt.Attachment{
		Name:       fmt.Sprintf("image-%d%s", index+1, extension),
		MIMEType:   mimeType,
		DataBase64: base64.StdEncoding.EncodeToString(data),
	}, nil
}

func validateRemoteImageURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" {
		return errors.New("image_url must be an absolute HTTPS URL without credentials or a fragment")
	}
	if port := parsed.Port(); port != "" && port != "443" {
		return errors.New("image_url HTTPS port must be 443")
	}
	return nil
}

func safeImageDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "443" {
		return nil, errors.New("remote image destination is not permitted")
	}
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addresses) == 0 {
		return nil, errors.New("remote image host could not be resolved")
	}
	for _, address := range addresses {
		if !publicImageIP(address.IP) {
			return nil, errors.New("remote image host resolved to a non-public address")
		}
	}
	dialer := net.Dialer{Timeout: 10 * time.Second, KeepAlive: -1}
	return dialer.DialContext(ctx, network, net.JoinHostPort(addresses[0].IP.String(), port))
}

func publicImageIP(ip net.IP) bool {
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		return !(v4[0] == 100 && v4[1]&0xc0 == 64) && !(v4[0] == 198 && (v4[1] == 18 || v4[1] == 19))
	}
	return true
}

func sanitizeImageFetchError(err error) error {
	message := strings.ToLower(err.Error())
	for _, safe := range []string{"non-public address", "could not be resolved", "redirected too many times", "not permitted"} {
		if strings.Contains(message, safe) {
			return errors.New(safe)
		}
	}
	return errors.New("network request failed")
}
