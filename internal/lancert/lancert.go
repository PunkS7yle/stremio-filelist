// Package lancert provides a publicly trusted TLS certificate for the
// machine's LAN address using local-ip.medicmobile.org: its DNS resolves
// 192-168-1-10.local-ip.medicmobile.org to 192.168.1.10, and it publishes a
// Let's Encrypt wildcard certificate (with its private key) for that zone.
//
// Stremio only installs addons from 127.0.0.1 or from HTTPS URLs with a valid
// certificate, so this is what lets a TV or phone on the LAN use the addon.
// The private key is public by design: it gives browsers a valid chain, not
// confidentiality against someone on your own network.
package lancert

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

const (
	KeysURL = "https://local-ip.medicmobile.org/keys"
	Zone    = "local-ip.medicmobile.org"
)

// Hostname is the name that resolves to ip in the service's DNS zone.
func Hostname(ip net.IP) string {
	return strings.ReplaceAll(ip.To4().String(), ".", "-") + "." + Zone
}

// LANIP returns the IPv4 address of the interface holding the default route.
// No packet is sent: connecting a UDP socket only selects the source address.
func LANIP() (net.IP, error) {
	c, err := net.Dial("udp4", "192.0.2.1:9") // TEST-NET-1, never routed
	if err != nil {
		return nil, fmt.Errorf("lancert: finding LAN address: %w", err)
	}
	defer c.Close()
	ip := c.LocalAddr().(*net.UDPAddr).IP.To4()
	if ip == nil || ip.IsLoopback() {
		return nil, errors.New("lancert: no IPv4 LAN address")
	}
	return ip, nil
}

// Provider serves the certificate and refreshes it periodically, since the
// service rotates it before expiry.
type Provider struct {
	url  string
	http *http.Client
	log  *slog.Logger
	cert atomic.Pointer[tls.Certificate]
}

// NewProvider fetches the certificate once; url is normally KeysURL.
func NewProvider(ctx context.Context, url string, log *slog.Logger) (*Provider, error) {
	p := &Provider{url: url, http: &http.Client{Timeout: 30 * time.Second}, log: log}
	cert, err := p.fetch(ctx)
	if err != nil {
		return nil, err
	}
	p.cert.Store(cert)
	return p, nil
}

func (p *Provider) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return p.cert.Load(), nil
}

// Expires is the current certificate's expiry.
func (p *Provider) Expires() time.Time { return p.cert.Load().Leaf.NotAfter }

// Refresh re-fetches every interval until ctx ends, keeping the old
// certificate when a fetch fails.
func (p *Provider) Refresh(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cert, err := p.fetch(ctx)
			if err != nil {
				p.log.Warn("refreshing LAN certificate", "err", err, "expires", p.Expires())
				continue
			}
			p.cert.Store(cert)
		}
	}
}

func (p *Provider) fetch(ctx context.Context) (*tls.Certificate, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lancert: fetching certificate: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("lancert: fetching certificate: HTTP %d", resp.StatusCode)
	}
	var keys struct {
		Fullchain string `json:"fullchain"`
		Privkey   string `json:"privkey"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&keys); err != nil {
		return nil, fmt.Errorf("lancert: decoding certificate response: %w", err)
	}
	cert, err := tls.X509KeyPair([]byte(keys.Fullchain), []byte(keys.Privkey))
	if err != nil {
		return nil, fmt.Errorf("lancert: invalid certificate: %w", err)
	}
	if time.Now().After(cert.Leaf.NotAfter) {
		return nil, fmt.Errorf("lancert: certificate expired %s", cert.Leaf.NotAfter.Format(time.DateOnly))
	}
	return &cert, nil
}
