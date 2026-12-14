package main

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"

	base "github.com/mygaru/dcr-sdk/gen/base1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// maxBodyBytes bounds a request body. The largest real request is a Target
// with a few identifiers and rules, far below this.
const maxBodyBytes = 1 << 20

// rpcClient is the part of the SDK client the gateway uses. Tests stand in for
// it; *client.ShardedClient satisfies it.
type rpcClient interface {
	Target(req *base.TargetRequest) (*base.TargetResponse, base.RPCServerResponseCode, error)
	Report(req *base.ReportRequest) (base.RPCServerResponseCode, error)
	Touch(req *base.TouchRequest) (*base.TouchResponse, base.RPCServerResponseCode, error)
	Link(req *base.LinkRequest) (base.RPCServerResponseCode, error)
	Ident(req *base.IdentRequest) (*base.IdentResponse, base.RPCServerResponseCode, error)
}

// gateway serves the RPC methods over HTTP and JSON.
type gateway struct {
	cli     rpcClient
	profile string // name of the environment, shown in /healthz and in the log
	token   string // bearer token every /v1 request must present
	logf    func(format string, args ...any)
}

// envelope is the body of every answer of an RPC route.
type envelope struct {
	// Code is the RPCServerResponseCode the cloud answered, by name (OK, OUTDATED, ...).
	Code string `json:"code"`
	// Error is the SDK error, when there is one.
	Error string `json:"error,omitempty"`
	// Response is the protobuf response in protojson, when the method has one.
	Response json.RawMessage `json:"response,omitempty"`
}

// op is one RPC method: how to make its request message and how to call it.
type op struct {
	newReq func() proto.Message
	call   func(req proto.Message) (proto.Message, base.RPCServerResponseCode, error)
}

func (g *gateway) ops() map[string]op {
	return map[string]op{
		"target": {
			newReq: func() proto.Message { return &base.TargetRequest{} },
			call: func(m proto.Message) (proto.Message, base.RPCServerResponseCode, error) {
				resp, code, err := g.cli.Target(m.(*base.TargetRequest))
				if resp == nil {
					return nil, code, err
				}
				return resp, code, err
			},
		},
		"report": {
			newReq: func() proto.Message { return &base.ReportRequest{} },
			call: func(m proto.Message) (proto.Message, base.RPCServerResponseCode, error) {
				code, err := g.cli.Report(m.(*base.ReportRequest))
				return nil, code, err
			},
		},
		"touch": {
			newReq: func() proto.Message { return &base.TouchRequest{} },
			call: func(m proto.Message) (proto.Message, base.RPCServerResponseCode, error) {
				resp, code, err := g.cli.Touch(m.(*base.TouchRequest))
				if resp == nil {
					return nil, code, err
				}
				return resp, code, err
			},
		},
		"link": {
			newReq: func() proto.Message { return &base.LinkRequest{} },
			call: func(m proto.Message) (proto.Message, base.RPCServerResponseCode, error) {
				code, err := g.cli.Link(m.(*base.LinkRequest))
				return nil, code, err
			},
		},
		"ident": {
			newReq: func() proto.Message { return &base.IdentRequest{} },
			call: func(m proto.Message) (proto.Message, base.RPCServerResponseCode, error) {
				resp, code, err := g.cli.Ident(m.(*base.IdentRequest))
				if resp == nil {
					return nil, code, err
				}
				return resp, code, err
			},
		},
	}
}

// routes returns the HTTP handler of the gateway.
func (g *gateway) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", g.healthz)
	for name, o := range g.ops() {
		mux.Handle("POST /v1/"+name, g.auth(g.rpc(name, o)))
	}
	return mux
}

func (g *gateway) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "profile": g.profile})
}

// auth lets a request through only with the gateway's bearer token.
func (g *gateway) auth(next http.Handler) http.Handler {
	want := []byte("Bearer " + g.token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := []byte(r.Header.Get("Authorization"))
		if subtle.ConstantTimeCompare(got, want) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, http.StatusUnauthorized, "unauthorized", "send the header Authorization: Bearer <token>")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// rpc decodes the JSON body into the request, calls the SDK and answers.
//
// HTTP status: 200 when the cloud answered with any code, including OUTDATED,
// INVALID_REQUEST or UNAUTHORIZED; the code is in the body. 502 when no answer
// came back at all (NETWORK_ERROR or UNKNOWN). 400 when the body is not a valid
// request; nothing is sent to the cloud then.
func (g *gateway) rpc(name string, o op) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
		if err != nil {
			writeError(w, http.StatusBadRequest, "body", "cannot read the request body: "+err.Error())
			return
		}
		if len(body) > maxBodyBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "body", "the request body is larger than 1 MiB")
			return
		}

		req := o.newReq()
		if err := (protojson.UnmarshalOptions{}).Unmarshal(body, req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}

		resp, code, callErr := o.call(req)

		out := envelope{Code: code.String()}
		if resp != nil {
			raw, err := protojson.Marshal(resp)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "marshal", err.Error())
				return
			}
			out.Response = raw
		}
		status := http.StatusOK
		if callErr != nil {
			out.Error = callErr.Error()
		}
		if code == base.RPCServerResponseCode_NETWORK_ERROR || code == base.RPCServerResponseCode_UNKNOWN {
			status = http.StatusBadGateway
		}

		g.logf("rpc=%s run=%s code=%s http=%d took=%s",
			name, strconv.Quote(r.Header.Get("X-QA-Run-Id")), code, status, time.Since(start).Round(time.Millisecond))
		writeJSON(w, status, out)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write response: %v", err)
	}
}

func writeError(w http.ResponseWriter, status int, kind, message string) {
	writeJSON(w, status, map[string]string{"error": kind, "message": message})
}
