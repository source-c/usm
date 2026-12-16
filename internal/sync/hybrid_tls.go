package sync

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/core/sec"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"

	libp2p "github.com/libp2p/go-libp2p"
	tptu "github.com/libp2p/go-libp2p/p2p/net/upgrader"
	libp2ptls "github.com/libp2p/go-libp2p/p2p/security/tls"
)

// ErrKeyExchangeNotPostQuantum is returned when a connection was not negotiated with the hybrid
// ML-KEM-768 + X25519 key exchange.
var ErrKeyExchangeNotPostQuantum = errors.New("connection key exchange is not post-quantum (X25519MLKEM768 over TLS 1.3 is required)")

// tlsStateProvider is implemented by secure connections that are backed by a TLS connection.
type tlsStateProvider interface {
	ConnectionState() tls.ConnectionState
}

// hybridTLSTransport is the libp2p TLS 1.3 security transport, restricted to connections whose key
// exchange is the hybrid ML-KEM-768 + X25519 (X25519MLKEM768). Traffic recorded today therefore
// stays confidential even if X25519 is broken by a quantum computer later.
//
// ATTN: it keeps the standard libp2p TLS protocol ID and handshake, so it interoperates with any
// libp2p peer whose TLS stack offers X25519MLKEM768 (the Go default). A peer that does not is refused.
type hybridTLSTransport struct {
	inner *libp2ptls.Transport
}

var _ sec.SecureTransport = (*hybridTLSTransport)(nil)

// newHybridTLSTransport creates the security transport. Its signature is the one libp2p expects
// from a security transport constructor.
func newHybridTLSTransport(id protocol.ID, key crypto.PrivKey, muxers []tptu.StreamMuxer) (*hybridTLSTransport, error) {
	inner, err := libp2ptls.New(id, key, muxers)
	if err != nil {
		return nil, err
	}
	return &hybridTLSTransport{inner: inner}, nil
}

// SecureInbound runs the TLS handshake as a server and refuses a non post-quantum key exchange.
func (t *hybridTLSTransport) SecureInbound(ctx context.Context, insecure net.Conn, p peer.ID) (sec.SecureConn, error) {
	conn, err := t.inner.SecureInbound(ctx, insecure, p)
	if err != nil {
		return nil, err
	}
	return verifiedHybridConn(conn)
}

// SecureOutbound runs the TLS handshake as a client and refuses a non post-quantum key exchange.
func (t *hybridTLSTransport) SecureOutbound(ctx context.Context, insecure net.Conn, p peer.ID) (sec.SecureConn, error) {
	conn, err := t.inner.SecureOutbound(ctx, insecure, p)
	if err != nil {
		return nil, err
	}
	return verifiedHybridConn(conn)
}

// ID returns the protocol ID negotiated for this security transport.
func (t *hybridTLSTransport) ID() protocol.ID {
	return t.inner.ID()
}

// verifiedHybridConn returns conn if its key exchange is post-quantum, and closes it otherwise.
// ATTN: the connection is handed to libp2p only after this check, so no stream is ever opened and
// no application data is exchanged over a connection that failed it.
func verifiedHybridConn(conn sec.SecureConn) (sec.SecureConn, error) {
	provider, ok := conn.(tlsStateProvider)
	if !ok {
		// Fail closed: without the TLS state the key exchange cannot be verified
		return nil, errors.Join(fmt.Errorf("%w: TLS state unavailable for %T", ErrKeyExchangeNotPostQuantum, conn), conn.Close())
	}

	if err := requireHybridKeyExchange(provider.ConnectionState()); err != nil {
		return nil, errors.Join(err, conn.Close())
	}

	return conn, nil
}

// requireHybridKeyExchange checks that a TLS connection uses TLS 1.3 with the X25519MLKEM768 key exchange.
func requireHybridKeyExchange(state tls.ConnectionState) error {
	if state.Version != tls.VersionTLS13 {
		return fmt.Errorf("%w: negotiated %s", ErrKeyExchangeNotPostQuantum, tls.VersionName(state.Version))
	}
	if state.CurveID != tls.X25519MLKEM768 {
		return fmt.Errorf("%w: negotiated %s", ErrKeyExchangeNotPostQuantum, state.CurveID)
	}
	return nil
}

// newHost creates the libp2p host used for sync: local TCP only, secured exclusively by TLS 1.3 with
// the hybrid post-quantum key exchange.
//
// ATTN: both restrictions are needed. Without the transport restriction a peer could be dialled over
// QUIC, which does its own TLS handshake that is not checked here; without the security restriction
// a peer could negotiate Noise, whose key exchange is X25519 only.
func newHost(priv crypto.PrivKey) (host.Host, error) {
	return libp2p.New(
		libp2p.Identity(priv),
		libp2p.ListenAddrStrings("/ip4/0.0.0.0/tcp/0"),
		libp2p.Transport(tcp.NewTCPTransport),
		libp2p.Security(libp2ptls.ID, newHybridTLSTransport),
	)
}
