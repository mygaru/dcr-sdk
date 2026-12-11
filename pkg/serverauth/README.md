# serverauth

`serverauth` keeps the RPC connection identity: the partner UUID read from the client certificate of an mTLS connection.

The SDK connects with mTLS only. A server must still refuse the requests of a connection that carries no identity (see below): `fastrpc` exchanges its own handshake before TLS starts, so the listener alone does not guarantee a client certificate.

## Server setup

Wrap the listener and pass `serverauth.NewTLSConfig` to `fastrpc.Server`:

```go
ln, err := net.Listen("tcp4", *listenAddr)
if err != nil {
	panic(err)
}

ln = serverauth.NewListener(ln)

server := &fastrpc.Server{
	SniffHeader:     sniffHeader,
	ProtocolVersion: protocolVersion,
	Handler:         Handler,
	NewHandlerCtx: func() fastrpc.HandlerCtx {
		return &contract.RequestCtx{}
	},
	TLSConfig: serverauth.NewTLSConfig(&tls.Config{
		Certificates: []tls.Certificate{serverCert},
	}, serverauth.MTLSConfig{
		Roots:       clientRoots,
		Issuer:      clientIssuer,
		RequireOCSP: true,
	}),
	CompressType:     fastrpc.CompressSnappy,
	PipelineRequests: true,
}

go server.Serve(ln)
```

## Business handlers

A connection that completed the mTLS handshake carries the certificate's UUID; a connection without one is refused:

```go
func Target(ctx *contract.RequestCtx) {
	// the partner (SGW) the certificate was issued to; the payer of a
	// Report is named on each rule
	partnerID, ok := serverauth.GetUUID(ctx.Conn())
	if !ok {
		handlers.WriteError(ctx, base.RPCServerResponseCode_UNAUTHORIZED, fmt.Errorf("mTLS client certificate is required"))
		return
	}

	_ = partnerID
}
```

## Notes

`SetUUID` binds an identity to a connection by other means. It is deprecated
and will be removed.
