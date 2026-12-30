package providers

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"strings"
	"time"

	utls "github.com/refraction-networking/utls"
)

const providerTLSHandshakeTimeout = 10 * time.Second

// NewOpenCodeZenHTTPClient returns an HTTP client using the standalone
// gateway's upstream TLS and HTTP/1.1 transport. A supplied standard transport
// contributes its proxy, dialer, and TLS trust settings. Custom RoundTrippers
// remain untouched so callers can provide their own test or proxy boundary.
func NewOpenCodeZenHTTPClient(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	copy := *client
	base, ok := client.Transport.(*http.Transport)
	if client.Transport != nil && !ok {
		return &copy
	}
	if base != nil {
		if base.DialTLSContext != nil || base.DialTLS != nil {
			return &copy
		}
		transport := NewOpenCodeZenHTTPTransport(base)
		copy.Transport = transport
		return &copy
	}
	copy.Transport = NewOpenCodeZenHTTPTransport(nil)
	return &copy
}

// NewOpenCodeZenHTTPTransport adapts a standard HTTP transport to OpenCode
// Zen's TLS and HTTP/1.1 requirements. Cloning a caller's transport preserves
// its dial policy, proxy settings, and connection limits, so it can also be
// used beneath a security RoundTripper.
func NewOpenCodeZenHTTPTransport(base *http.Transport) *http.Transport {
	if base == nil {
		return newProviderHTTPTransport(nil, nil)
	}
	var tlsConfig *tls.Config
	var dialContext func(context.Context, string, string) (net.Conn, error)
	base = base.Clone()
	if base.TLSClientConfig != nil {
		tlsConfig = base.TLSClientConfig.Clone()
	}
	dialContext = base.DialContext
	if tlsConfig == nil {
		tlsConfig = &tls.Config{}
	}
	tlsConfig.NextProtos = []string{"http/1.1"}
	base.TLSClientConfig = tlsConfig
	base.ForceAttemptHTTP2 = false
	base.DialTLS = nil
	base.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if dialContext == nil {
			return dialProviderTLS(ctx, network, addr, base.TLSClientConfig)
		}
		return dialProviderTLSWithDialer(ctx, network, addr, base.TLSClientConfig, dialContext)
	}
	return base
}

func newProviderHTTPTransport(config *tls.Config, dialContext func(context.Context, string, string) (net.Conn, error)) *http.Transport {
	if config == nil {
		config = &tls.Config{NextProtos: []string{"http/1.1"}}
	}
	transport := &http.Transport{
		Proxy:             http.ProxyFromEnvironment,
		TLSClientConfig:   config,
		ForceAttemptHTTP2: false,
	}
	transport.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if dialContext == nil {
			return dialProviderTLS(ctx, network, addr, transport.TLSClientConfig)
		}
		return dialProviderTLSWithDialer(ctx, network, addr, transport.TLSClientConfig, dialContext)
	}
	return transport
}

func dialProviderTLS(ctx context.Context, network, addr string, config *tls.Config) (net.Conn, error) {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	return dialProviderTLSWithDialer(ctx, network, addr, config, dialer.DialContext)
}

func dialProviderTLSWithDialer(
	ctx context.Context,
	network, addr string,
	config *tls.Config,
	dialContext func(context.Context, string, string) (net.Conn, error),
) (net.Conn, error) {
	if config == nil {
		config = &tls.Config{}
	} else {
		config = config.Clone()
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = strings.Trim(addr, "[]")
	}
	serverName := config.ServerName
	if serverName == "" {
		serverName = host
	}
	conn, err := dialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	utlsConfig := &utls.Config{
		Rand:                   config.Rand,
		Time:                   config.Time,
		RootCAs:                config.RootCAs,
		ServerName:             serverName,
		InsecureSkipVerify:     config.InsecureSkipVerify,
		KeyLogWriter:           config.KeyLogWriter,
		MinVersion:             config.MinVersion,
		MaxVersion:             config.MaxVersion,
		SessionTicketsDisabled: config.SessionTicketsDisabled,
	}
	tlsConn := utls.UClient(conn, utlsConfig, utls.HelloCustom)
	if err := tlsConn.ApplyPreset(providerClientHelloSpec(serverName)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	keyShares := tlsConn.HandshakeState.State13.KeyShareKeys
	if keyShares.MlkemEcdhe != nil {
		keyShares.Ecdhe = keyShares.MlkemEcdhe
	}
	handshakeCtx, cancel := context.WithTimeout(ctx, providerTLSHandshakeTimeout)
	defer cancel()
	if err := tlsConn.HandshakeContext(handshakeCtx); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return tlsConn, nil
}

// providerClientHelloSpec mirrors the ClientHello used by the standalone
// gateway. Keep this spec per connection because uTLS fills GREASE and
// ephemeral key shares while applying it.
func providerClientHelloSpec(serverName string) *utls.ClientHelloSpec {
	return &utls.ClientHelloSpec{
		TLSVersMin: utls.VersionTLS12,
		TLSVersMax: utls.VersionTLS13,
		CipherSuites: []uint16{
			utls.TLS_AES_128_GCM_SHA256,
			utls.TLS_AES_256_GCM_SHA384,
			utls.TLS_CHACHA20_POLY1305_SHA256,
			utls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
			utls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
			utls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
			utls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
			utls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305,
			utls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305,
			utls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA,
			utls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA,
			utls.TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA,
			utls.TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA,
			utls.TLS_RSA_WITH_AES_128_GCM_SHA256,
			utls.TLS_RSA_WITH_AES_256_GCM_SHA384,
			utls.TLS_RSA_WITH_AES_128_CBC_SHA,
			utls.TLS_RSA_WITH_AES_256_CBC_SHA,
		},
		CompressionMethods: []uint8{0},
		Extensions: []utls.TLSExtension{
			&utls.SNIExtension{ServerName: serverName},
			&utls.ExtendedMasterSecretExtension{},
			&utls.RenegotiationInfoExtension{Renegotiation: utls.RenegotiateNever},
			&utls.SupportedCurvesExtension{Curves: []utls.CurveID{
				utls.X25519MLKEM768,
				utls.X25519,
				utls.CurveP256,
				utls.CurveP384,
			}},
			&utls.SupportedPointsExtension{SupportedPoints: []uint8{0}},
			&utls.SessionTicketExtension{},
			&utls.ALPNExtension{AlpnProtocols: []string{"http/1.1"}},
			&utls.StatusRequestExtension{},
			&utls.SignatureAlgorithmsExtension{SupportedSignatureAlgorithms: []utls.SignatureScheme{
				utls.ECDSAWithP256AndSHA256,
				utls.PSSWithSHA256,
				utls.PKCS1WithSHA256,
				utls.ECDSAWithP384AndSHA384,
				utls.PSSWithSHA384,
				utls.PKCS1WithSHA384,
				utls.PSSWithSHA512,
				utls.PKCS1WithSHA512,
				utls.Ed25519,
				utls.ECDSAWithP521AndSHA512,
				utls.PKCS1WithSHA1,
			}},
			&utls.SCTExtension{},
			&utls.KeyShareExtension{KeyShares: []utls.KeyShare{{Group: utls.X25519MLKEM768}}},
			&utls.PSKKeyExchangeModesExtension{Modes: []uint8{utls.PskModeDHE}},
			&utls.SupportedVersionsExtension{Versions: []uint16{utls.VersionTLS13, utls.VersionTLS12}},
		},
	}
}
