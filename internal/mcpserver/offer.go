package mcpserver

import (
	"context"
	"reflect"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// offerHint is for clients that keep the list of tools from an older version,
// as ChatGPT does until somebody refreshes it there.
const offerHint = "If you have fewer tools than tools_offered, or a tool lacks an argument, your client keeps an old list: the user has to refresh this server's tools in the client's settings, or remove and add it again, and start a new chat."

// started is when this process began.
var started = time.Now()

// offer is which tools the user of a request gets.
type offer struct {
	Version string `json:"version"`
	Tools   int    `json:"tools_offered"`
	Hint    string `json:"hint"`

	names []string
	off   map[string][]string // by the option they need
}

type offerKey struct{}

// pass is a middleware that lets the tools see the offer.
func (o *offer) pass(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		return next(context.WithValue(ctx, offerKey{}, o), method, req)
	}
}

func offerOf(ctx context.Context) *offer {
	o, _ := ctx.Value(offerKey{}).(*offer)
	return o
}

var outputSchemas sync.Map // reflect.Type to *jsonschema.Schema

// outputSchema describes a tool's answer and allows for more fields than it
// names. Some clients check answers against the list of tools they once read;
// with a closed schema every new field would break the tool for them.
func outputSchema[Out any]() *jsonschema.Schema {
	t := reflect.TypeFor[Out]()
	if s, ok := outputSchemas.Load(t); ok {
		return s.(*jsonschema.Schema)
	}
	s, err := jsonschema.ForType(t, &jsonschema.ForOptions{})
	if err != nil {
		panic(err) // as AddTool does; the types are fixed
	}
	open(s)
	kept, _ := outputSchemas.LoadOrStore(t, s)
	return kept.(*jsonschema.Schema)
}

func open(s *jsonschema.Schema) {
	if s == nil {
		return
	}
	if a := s.AdditionalProperties; a != nil && a.Not != nil {
		s.AdditionalProperties = nil
	}
	open(s.AdditionalProperties) // of a map: what it holds
	open(s.Items)
	for _, p := range s.Properties {
		open(p)
	}
}
