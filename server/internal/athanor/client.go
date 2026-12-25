// Package athanor is SmartFactory's side of Athanor: the governed knowledge service beside an
// installation. SmartFactory decides what should be governed (each company's vocabulary and the
// documents in its library) and Athanor does the governing — alchemy extracts and checks under the
// vocabulary, a person answers what it holds for review, and the result goes into Athanor's
// CortexDB brain with where each fact came from. Everything goes over gRPC on Athanor's one port:
// alchemy.v1 for the pipeline, athanor.v1 for loads and vocabulary versions.
//
// The company's own knowledge base (internal/knowledge) is not touched by any of this: it stays
// what search and the assistants walk, written from the factory's own data.
package athanor

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	alchemyv1 "github.com/liliang-cn/alchemy/proto/alchemy/v1"
	athanorv1 "github.com/liliang-cn/athanor/proto/athanor/v1"
)

// Model is an OpenAI-compatible endpoint a job is extracted (or embedded) with. Athanor keeps no
// model configuration: it travels with every job.
type Model struct {
	Name, Endpoint, APIKey string
	// ResponseFormat controls alchemy v0.8.0 structured extraction ("auto", "json_schema", or "json_object").
	ResponseFormat string
}

func (m Model) set() bool { return m.Name != "" && m.Endpoint != "" }

// proto is the endpoint with options of its kind: an LLM is asked for repeatable structured
// answers (alchemy v0.8.0 JSON Schema with automatic fallback), an embedder takes neither.
func (m Model) proto(llm bool) *alchemyv1.ModelEndpoint {
	if !m.set() {
		return nil
	}
	opts := map[string]string{"timeout": "300s"}
	if llm {
		opts["temperature"] = "0"
		opts["response_format"] = cmpOr(strings.TrimSpace(m.ResponseFormat), "auto")
	}
	return &alchemyv1.ModelEndpoint{Name: m.Name, Endpoint: m.Endpoint, ApiKey: m.APIKey, Options: opts}
}

// Config says where Athanor is and what jobs are run with.
type Config struct {
	// Addr is Athanor's gRPC address (host:port).
	Addr string
	// Key is the bearer key Athanor's policy gives this installation (read-write).
	Key string
	// TLS dials with TLS; off for an Athanor on the same machine or the tailnet.
	TLS bool
	// LLM extracts documents; Embedder, when set, gives the passages vectors, without which
	// Athanor's brain keeps the graph and not the passages' text.
	LLM      Model
	Embedder Model
	// By is the name SmartFactory's acts are recorded under.
	By string
}

// ConfigFromEnv reads ATHANOR_ADDR, ATHANOR_KEY_FILE (or ATHANOR_KEY), ATHANOR_TLS, the extraction
// model ATHANOR_LLM_BASE_URL / _MODEL / _API_KEY (each defaulting to the assistants' LLM_*), and
// the embedder ATHANOR_EMBED_BASE_URL / _MODEL / _API_KEY. ok is false when ATHANOR_ADDR is unset.
func ConfigFromEnv() (c Config, ok bool, err error) {
	c.Addr = strings.TrimSpace(os.Getenv("ATHANOR_ADDR"))
	if c.Addr == "" {
		return c, false, nil
	}
	c.Key = strings.TrimSpace(os.Getenv("ATHANOR_KEY"))
	if f := strings.TrimSpace(os.Getenv("ATHANOR_KEY_FILE")); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return c, false, fmt.Errorf("ATHANOR_KEY_FILE: %w", err)
		}
		c.Key = strings.TrimSpace(string(b))
	}
	if c.Key == "" {
		return c, false, errors.New("ATHANOR_ADDR is set without ATHANOR_KEY_FILE or ATHANOR_KEY")
	}
	c.TLS = os.Getenv("ATHANOR_TLS") == "1"
	env := func(name, fallback string) string {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
		return strings.TrimSpace(os.Getenv(fallback))
	}
	c.LLM = Model{
		Name:           env("ATHANOR_LLM_MODEL", "LLM_MODEL"),
		Endpoint:       env("ATHANOR_LLM_BASE_URL", "LLM_BASE_URL"),
		APIKey:         env("ATHANOR_LLM_API_KEY", "LLM_API_KEY"),
		ResponseFormat: strings.TrimSpace(os.Getenv("ATHANOR_RESPONSE_FORMAT")),
	}
	if !c.LLM.set() {
		return c, false, errors.New("ATHANOR_ADDR is set but no model to extract documents with (ATHANOR_LLM_* or LLM_*)")
	}
	c.Embedder = Model{Name: os.Getenv("ATHANOR_EMBED_MODEL"), Endpoint: os.Getenv("ATHANOR_EMBED_BASE_URL"), APIKey: os.Getenv("ATHANOR_EMBED_API_KEY")}
	c.By = "smartfactory"
	return c, true, nil
}

// Client is one connection to Athanor, carrying both services.
type Client struct {
	cfg      Config
	conn     *grpc.ClientConn
	pipeline alchemyv1.AlchemyClient
	gov      athanorv1.AthanorClient
}

func Dial(cfg Config) (*Client, error) {
	creds := insecure.NewCredentials()
	if cfg.TLS {
		creds = credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	}
	conn, err := grpc.NewClient(cfg.Addr, grpc.WithTransportCredentials(creds),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(64<<20), grpc.MaxCallSendMsgSize(64<<20)))
	if err != nil {
		return nil, fmt.Errorf("athanor: dial %s: %w", cfg.Addr, err)
	}
	return &Client{cfg: cfg, conn: conn, pipeline: alchemyv1.NewAlchemyClient(conn), gov: athanorv1.NewAthanorClient(conn)}, nil
}

func (c *Client) Close() error { return c.conn.Close() }

// Conn is the connection, for a reader of the brain (cortexdb.v1 is served on it too).
func (c *Client) Conn() *grpc.ClientConn { return c.conn }

// auth puts the key on a call.
func (c *Client) auth(ctx context.Context) context.Context {
	return metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+c.cfg.Key)
}

// BrainHealth fetches Athanor's brain health diagnostics (CortexDB GraphHealth + ContractTally + active follows/loads).
func (c *Client) BrainHealth(ctx context.Context) (*athanorv1.BrainHealthResponse, error) {
	return c.gov.BrainHealth(c.auth(ctx), &athanorv1.BrainHealthRequest{})
}
