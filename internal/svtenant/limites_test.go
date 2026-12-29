package svtenant

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wundergraph/cosmo/router/core"
)

type operacion struct {
	core.OperationContext
	texto, tipo string
}

func (o operacion) Content() string { return o.texto }
func (o operacion) Type() string    { return o.tipo }

type ctxOperacion struct {
	core.RequestContext
	r      *http.Request
	op     operacion
	claves map[string]any
}

func (c ctxOperacion) Request() *http.Request           { return c.r }
func (c ctxOperacion) Operation() core.OperationContext { return c.op }
func (c ctxOperacion) Set(k string, v any)              { c.claves[k] = v }
func (c ctxOperacion) Get(k string) (any, bool)         { v, ok := c.claves[k]; return v, ok }

func TestExcesoAlias(t *testing.T) {
	m := &Modulo{MaxAlias: 2}
	for q, pasa := range map[string]bool{
		"{ a b c d }":                                   true,
		"{ x: a y: b c }":                               true,
		"{ x: a y: b z: c }":                            false,
		"{ a { x: b y: c { z: d } } }":                  false,
		"query Q($v: Int) { x: a(b: $v) c { y: d } }":   true,
		"subscription { x: a { y: b ... on C { z: d}}}": false,
		"{ a": false, // no se pudo revisar
	} {
		if msg := m.excesoAlias(q); (msg == "") != pasa {
			t.Errorf("%s: %q, pasa = %v", q, msg, pasa)
		}
	}
}

func TestOnOriginRequest(t *testing.T) {
	ahora := time.Now()
	m := &Modulo{MaxAlias: 1, timeout: 5 * time.Second, ahora: func() time.Time { return ahora }}
	http1 := httptest.NewRequest(http.MethodPost, "/graphql", nil)
	ws := httptest.NewRequest(http.MethodGet, "/graphql", nil)
	ws.Header.Set("Connection", "Upgrade")
	ws.Header.Set("Upgrade", "websocket")
	llamar := func(c ctxOperacion) (time.Time, *http.Response) {
		r, res := m.OnOriginRequest(httptest.NewRequest(http.MethodPost, "http://subgrafo/graphql", nil), c)
		if r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("el subgrafo podría responder comprimido")
		}
		fin, _ := r.Context().Deadline()
		return fin, res
	}

	if fin, res := llamar(ctxOperacion{r: http1, op: operacion{texto: "{ a }", tipo: "query"}}); !fin.IsZero() || res != nil {
		t.Errorf("HTTP: fin %v, respuesta %v; ya lo cubren RouterOnRequest y Middleware", fin, res)
	}
	c := ctxOperacion{r: ws, op: operacion{texto: "{ a }", tipo: "query"}, claves: map[string]any{}}
	inicio := ahora
	for range 2 { // la segunda llamada no estira el plazo
		if fin, res := llamar(c); !fin.Equal(inicio.Add(5*time.Second)) || res != nil {
			t.Errorf("WebSocket: fin %v, respuesta %v", fin, res)
		}
		ahora = ahora.Add(time.Second)
	}
	if fin, res := llamar(ctxOperacion{r: ws, op: operacion{texto: "subscription { a }", tipo: "subscription"}}); !fin.IsZero() || res != nil {
		t.Errorf("suscripción: fin %v, respuesta %v", fin, res)
	}
	_, res := llamar(ctxOperacion{r: ws, op: operacion{texto: "{ x: a y: b }", tipo: "query"}})
	if res == nil {
		t.Fatal("WebSocket con alias de más: llegó al subgrafo")
	}
	if b, _ := io.ReadAll(res.Body); !strings.Contains(string(b), codigoAlias) {
		t.Errorf("%s", b)
	}
}
