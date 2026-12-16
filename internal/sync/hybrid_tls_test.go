package sync

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"net"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/security/noise"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	libp2p "github.com/libp2p/go-libp2p"
	libp2ptls "github.com/libp2p/go-libp2p/p2p/security/tls"
)

const hybridTestTimeout = 10 * time.Second

// newTestKey generates an Ed25519 identity key.
func newTestKey(t *testing.T) crypto.PrivKey {
	t.Helper()

	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	require.NoError(t, err)
	return priv
}

// newTestSyncHost creates a host exactly like the sync service does.
func newTestSyncHost(t *testing.T) host.Host {
	t.Helper()

	h, err := newHost(newTestKey(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = h.Close() })
	return h
}

// connect dials from one host to another.
func connect(t *testing.T, from, to host.Host) error {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), hybridTestTimeout)
	defer cancel()
	return from.Connect(ctx, peer.AddrInfo{ID: to.ID(), Addrs: to.Addrs()})
}

func TestRequireHybridKeyExchange(t *testing.T) {
	tests := map[string]struct {
		state   tls.ConnectionState
		wantErr bool
	}{
		"hybrid over TLS 1.3":    {state: tls.ConnectionState{Version: tls.VersionTLS13, CurveID: tls.X25519MLKEM768}},
		"X25519 only":            {state: tls.ConnectionState{Version: tls.VersionTLS13, CurveID: tls.X25519}, wantErr: true},
		"P-256":                  {state: tls.ConnectionState{Version: tls.VersionTLS13, CurveID: tls.CurveP256}, wantErr: true},
		"no key exchange":        {state: tls.ConnectionState{Version: tls.VersionTLS13}, wantErr: true},
		"hybrid but not TLS 1.3": {state: tls.ConnectionState{Version: tls.VersionTLS12, CurveID: tls.X25519MLKEM768}, wantErr: true},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			err := requireHybridKeyExchange(tt.state)
			if tt.wantErr {
				require.ErrorIs(t, err, ErrKeyExchangeNotPostQuantum)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestSyncHosts_ConnectWithHybridKeyExchange(t *testing.T) {
	a := newTestSyncHost(t)
	b := newTestSyncHost(t)

	require.NoError(t, connect(t, a, b))

	conns := a.Network().ConnsToPeer(b.ID())
	require.NotEmpty(t, conns)
	for _, c := range conns {
		assert.Equal(t, libp2ptls.ID, string(c.ConnState().Security), "only TLS may secure sync connections")
		assert.Equal(t, "tcp", c.ConnState().Transport, "only TCP may carry sync connections")
	}
}

func TestSyncHost_OnlyListensOnTCP(t *testing.T) {
	h := newTestSyncHost(t)

	require.NotEmpty(t, h.Addrs())
	for _, addr := range h.Addrs() {
		assert.Contains(t, addr.String(), "/tcp/")
		assert.NotContains(t, addr.String(), "quic")
	}
}

func TestSyncHost_InteroperatesWithDefaultLibp2pPeer(t *testing.T) {
	// A peer running an earlier USM version: default libp2p security (TLS first, then Noise),
	// whose Go TLS stack offers the hybrid key exchange by default
	legacy, err := libp2p.New(libp2p.Identity(newTestKey(t)), libp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = legacy.Close() })

	t.Run("dialling the earlier version", func(t *testing.T) {
		current := newTestSyncHost(t)
		require.NoError(t, connect(t, current, legacy))
		for _, c := range current.Network().ConnsToPeer(legacy.ID()) {
			assert.Equal(t, libp2ptls.ID, string(c.ConnState().Security))
		}
	})

	t.Run("dialled by the earlier version", func(t *testing.T) {
		current := newTestSyncHost(t)
		require.NoError(t, connect(t, legacy, current))
		for _, c := range current.Network().ConnsToPeer(legacy.ID()) {
			assert.Equal(t, libp2ptls.ID, string(c.ConnState().Security))
		}
	})
}

func TestSyncHost_RefusesNoiseOnlyPeer(t *testing.T) {
	// Noise negotiates X25519 only, so a peer that offers nothing else must not get a connection
	noiseOnly, err := libp2p.New(
		libp2p.Identity(newTestKey(t)),
		libp2p.ListenAddrStrings("/ip4/127.0.0.1/tcp/0"),
		libp2p.Security(noise.ID, noise.New),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = noiseOnly.Close() })

	current := newTestSyncHost(t)

	require.Error(t, connect(t, current, noiseOnly))
	require.Error(t, connect(t, noiseOnly, current))
	assert.Empty(t, current.Network().ConnsToPeer(noiseOnly.ID()))
}

// tcpConnPair returns the two ends of a loopback TCP connection.
func tcpConnPair(t *testing.T) (client, server net.Conn) {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()

	client, err = net.Dial("tcp", listener.Addr().String())
	require.NoError(t, err)
	server, err = listener.Accept()
	require.NoError(t, err)

	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
	})
	return client, server
}

// handshakeResult is the outcome of one side of a handshake over a pipe.
type handshakeResult struct {
	state tls.ConnectionState
	err   error
}

// dialTLS runs a libp2p TLS client handshake over conn, offering only the given key exchanges.
func dialTLS(t *testing.T, conn net.Conn, serverID peer.ID, curves []tls.CurveID) <-chan handshakeResult {
	t.Helper()

	identity, err := libp2ptls.NewIdentity(newTestKey(t))
	require.NoError(t, err)
	config, _ := identity.ConfigForPeer(serverID)
	config.CurvePreferences = curves

	result := make(chan handshakeResult, 1)
	go func() {
		client := tls.Client(conn, config)
		err := client.Handshake()
		result <- handshakeResult{state: client.ConnectionState(), err: err}
	}()
	return result
}

func TestHybridTLSTransport_RefusesClassicalKeyExchange(t *testing.T) {
	serverKey := newTestKey(t)
	serverID, err := peer.IDFromPrivateKey(serverKey)
	require.NoError(t, err)

	transport, err := newHybridTLSTransport(libp2ptls.ID, serverKey, nil)
	require.NoError(t, err)
	assert.Equal(t, libp2ptls.ID, string(transport.ID()))

	tests := map[string]struct {
		curves  []tls.CurveID
		wantErr bool
	}{
		"hybrid offered":            {curves: []tls.CurveID{tls.X25519MLKEM768}},
		"hybrid and X25519 offered": {curves: []tls.CurveID{tls.X25519, tls.X25519MLKEM768}},
		"X25519 only":               {curves: []tls.CurveID{tls.X25519}, wantErr: true},
		"P-256 only":                {curves: []tls.CurveID{tls.CurveP256}, wantErr: true},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			clientConn, serverConn := tcpConnPair(t)

			ctx, cancel := context.WithTimeout(context.Background(), hybridTestTimeout)
			defer cancel()

			clientResult := dialTLS(t, clientConn, serverID, tt.curves)
			secured, err := transport.SecureInbound(ctx, serverConn, "")

			if tt.wantErr {
				require.ErrorIs(t, err, ErrKeyExchangeNotPostQuantum)
				assert.Nil(t, secured, "a connection without a post-quantum key exchange must never be handed out")
				return
			}

			require.NoError(t, err)
			require.NotNil(t, secured)
			t.Cleanup(func() { _ = secured.Close() })

			client := <-clientResult
			require.NoError(t, client.err)
			assert.Equal(t, tls.X25519MLKEM768, client.state.CurveID, "the hybrid key exchange must be chosen whenever it is offered")
		})
	}
}
