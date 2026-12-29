package svtenant

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/wundergraph/cosmo/router/core"
	"github.com/wundergraph/cosmo/router/pkg/authentication"
	"github.com/wundergraph/cosmo/router/pkg/pubsub/datasource"
	natspubsub "github.com/wundergraph/cosmo/router/pkg/pubsub/nats"
)

const (
	tA = "01938f00-0000-7000-8000-00000000e00a"
	tB = "01938f00-0000-7000-8000-00000000e00b"
)

type token map[string]any

func (a token) Authenticator() string         { return "prueba" }
func (a token) Claims() authentication.Claims { return authentication.Claims(a) }
func (a token) SetScopes([]string)            {}
func (a token) Scopes() []string              { return nil }

func deTenant(ids ...string) token {
	obj := map[string]any{}
	for _, id := range ids {
		obj[id] = map[string]any{}
	}
	return token{"tenant": obj, "exp": float64(ahoraPrueba.Unix() + 1)}
}

var ahoraPrueba = time.Unix(1_800_000_000, 0)

func moduloPrueba() *Modulo { return &Modulo{ahora: func() time.Time { return ahoraPrueba }} }

// Las interfaces embebidas dejan en nil lo que el módulo no debe usar.
type ctxCrear struct {
	core.SubscriptionOnCreateHandlerContext
	aut authentication.Authentication
	cfg datasource.SubscriptionEventConfiguration
}

func (c ctxCrear) Authentication() authentication.Authentication { return c.aut }
func (c ctxCrear) SubscriptionEventConfiguration() datasource.SubscriptionEventConfiguration {
	return c.cfg
}

type otroProveedor struct {
	datasource.SubscriptionEventConfiguration
}

func TestSubscriptionOnCreate(t *testing.T) {
	const bien = "ui._tenant_.ventas.resultado.v1"
	casos := []struct {
		nombre   string
		aut      authentication.Authentication
		subjects []string
		quiere   string // vacío = se rechaza
	}{
		{"tenant del token", deTenant(tA), []string{bien}, "ui." + tA + ".ventas.resultado.v1"},
		{"otro tenant, otro subject", deTenant(tB), []string{bien}, "ui." + tB + ".ventas.resultado.v1"},
		{"sin autenticación", nil, []string{bien}, ""},
		{"token sin tenant", token{"exp": float64(ahoraPrueba.Unix() + 1)}, []string{bien}, ""},
		{"token vencido", token{"tenant": map[string]any{tA: nil}, "exp": float64(ahoraPrueba.Unix())}, []string{bien}, ""},
		{"dos tenants", deTenant(tA, tB), []string{bien}, ""},
		{"tenant como texto", token{"tenant": tA, "exp": float64(ahoraPrueba.Unix() + 1)}, []string{bien}, ""},
		{"tenant comodín", deTenant("*"), []string{bien}, ""},
		{"tenant con punto", deTenant("a.b"), []string{bien}, ""},
		{"tenant en mayúsculas", deTenant(strings.ToUpper(tA)), []string{bien}, ""},
		{"sin subjects", deTenant(tA), nil, ""},
		{"subject con un tenant fijo", deTenant(tA), []string{"ui." + tB + ".ventas.resultado.v1"}, ""},
		{"subject fuera de ui", deTenant(tA), []string{"sv.ventas.resultado.v1"}, ""},
		{"marcador en otra posición", deTenant(tA), []string{"ui.ventas._tenant_.v1"}, ""},
		{"solo la raíz", deTenant(tA), []string{"ui._tenant_"}, ""},
		{"argumento *", deTenant(tA), []string{"ui._tenant_.ventas.resultado.*"}, ""},
		{"argumento >", deTenant(tA), []string{"ui._tenant_.ventas.resultado.>"}, ""},
		{"argumento vacío", deTenant(tA), []string{"ui._tenant_.ventas.resultado."}, ""},
		{"argumento con espacio", deTenant(tA), []string{"ui._tenant_.ventas.resultado.a b"}, ""},
		{"argumento igual al marcador", deTenant(tA), []string{"ui._tenant_.ventas.resultado._tenant_"}, ""},
		{"el segundo subject es malo", deTenant(tA), []string{bien, "ui.x.y"}, ""},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			cfg := &natspubsub.SubscriptionEventConfiguration{Subjects: c.subjects}
			err := moduloPrueba().SubscriptionOnCreate(ctxCrear{aut: c.aut, cfg: cfg})
			if c.quiere == "" {
				if err == nil {
					t.Fatalf("se esperaba rechazo; subjects %v", cfg.Subjects)
				}
				return
			}
			if err != nil || len(cfg.Subjects) != 1 || cfg.Subjects[0] != c.quiere {
				t.Fatalf("subjects %v, err %v; quiere %s", cfg.Subjects, err, c.quiere)
			}
		})
	}
	t.Run("otro proveedor", func(t *testing.T) {
		if err := moduloPrueba().SubscriptionOnCreate(ctxCrear{aut: deTenant(tA), cfg: otroProveedor{}}); err == nil {
			t.Fatal("se esperaba rechazo")
		}
	})
}

type ctxRecibir struct {
	core.StreamReceiveEventHandlerContext
	aut authentication.Authentication
}

func (c ctxRecibir) Authentication() authentication.Authentication { return c.aut }

func TestOnReceiveEvents(t *testing.T) {
	ahora, m := ahoraPrueba, moduloPrueba()
	casos := []struct {
		nombre string
		aut    authentication.Authentication
		pasa   bool
	}{
		{"vigente", token{"exp": float64(ahora.Unix() + 1)}, true},
		{"en el segundo de exp", token{"exp": float64(ahora.Unix())}, false},
		{"vencido", token{"exp": float64(ahora.Unix() - 1)}, false},
		{"sin exp", token{}, false},
		{"exp como texto", token{"exp": "9999999999"}, false},
		{"sin autenticación", nil, false},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			_, err := m.OnReceiveEvents(ctxRecibir{aut: c.aut}, datasource.StreamEvents{})
			if (err == nil) != c.pasa {
				t.Fatalf("err = %v, pasa = %v", err, c.pasa)
			}
		})
	}
}

type ctxPeticion struct {
	core.RequestContext
	w http.ResponseWriter
	r *http.Request
}

func (c ctxPeticion) ResponseWriter() http.ResponseWriter { return c.w }
func (c ctxPeticion) Request() *http.Request              { return c.r }

func TestRouterOnRequest(t *testing.T) {
	m := &Modulo{TimeoutGlobal: "5s", MaxMensajeWS: 10, MaxAlias: 1}
	if err := m.Provision(nil); err != nil {
		t.Fatal(err)
	}
	var res *httptest.ResponseRecorder
	pedir := func(r *http.Request) (conDeadline, envuelto bool) {
		res = httptest.NewRecorder()
		m.RouterOnRequest(ctxPeticion{w: res, r: r}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, conDeadline = r.Context().Deadline()
			_, envuelto = w.(*escritorWS)
		}))
		return conDeadline, envuelto
	}
	if d, e := pedir(httptest.NewRequest(http.MethodPost, "/graphql", nil)); !d || e {
		t.Errorf("POST: deadline %v, envuelto %v", d, e)
	}
	ws := httptest.NewRequest(http.MethodGet, "/graphql", nil)
	ws.Header.Set("Connection", "Upgrade")
	ws.Header.Set("Upgrade", "websocket")
	if d, e := pedir(ws); d || !e {
		t.Errorf("WebSocket: deadline %v, envuelto %v", d, e)
	}
	// Solo Upgrade, sin Connection: no es un handshake.
	mitad := httptest.NewRequest(http.MethodGet, "/graphql?query={a}", nil)
	mitad.Header.Set("Upgrade", "websocket")
	postWS := ws.Clone(t.Context())
	postWS.Method = http.MethodPost
	for nombre, r := range map[string]*http.Request{
		"GET": httptest.NewRequest(http.MethodGet, "/graphql?query={a}", nil), "HEAD": httptest.NewRequest(http.MethodHead, "/graphql", nil),
		"GET con medio handshake": mitad, "POST con handshake": postWS,
	} {
		if d, e := pedir(r); d || e || res.Code != http.StatusMethodNotAllowed || res.Header().Get("Allow") == "" {
			t.Errorf("%s: %d, llegó a Cosmo = %v", nombre, res.Code, d || e)
		}
	}
}

func TestProvision(t *testing.T) {
	for nombre, m := range map[string]*Modulo{
		"sin timeout":      {MaxMensajeWS: 1, MaxAlias: 1},
		"timeout inválido": {TimeoutGlobal: "5", MaxMensajeWS: 1, MaxAlias: 1},
		"timeout 0":        {TimeoutGlobal: "0s", MaxMensajeWS: 1, MaxAlias: 1},
		"sin tope de WS":   {TimeoutGlobal: "5s", MaxAlias: 1},
		"sin max_alias":    {TimeoutGlobal: "5s", MaxMensajeWS: 1},
	} {
		if err := m.Provision(nil); err == nil {
			t.Errorf("%s: se esperaba error", nombre)
		}
	}
}

type ctxOrigen struct {
	core.RequestContext
	err error
}

func (c ctxOrigen) Logger() *zap.Logger { return zap.NewNop() }
func (c ctxOrigen) SendError() error    { return c.err }

func TestOnOriginResponse(t *testing.T) {
	con := func(estado int, tipo, cuerpo string) *http.Response {
		return &http.Response{StatusCode: estado, Header: http.Header{"Content-Type": {tipo}}, Body: io.NopCloser(strings.NewReader(cuerpo))}
	}
	de := func(estado int, tipo string) *http.Response { return con(estado, tipo, "interno") }
	const errores = `{"errors":[{"message":"x"}]}`
	casos := []struct {
		nombre string
		resp   *http.Response
		estado int // 0 = pasa sin cambios
	}{
		{"GraphQL", con(200, "application/json; charset=utf-8", `{"data":{"a":1}}`), 0},
		{"GraphQL con data null y errors", con(200, "application/json", `{"data":null,"errors":[{"message":"x"}]}`), 0},
		{"JSON que no es GraphQL", con(200, "application/json", `{"detalle":"interno"}`), 200},
		{"data null sin errors", con(200, "application/json", `{"data":null}`), 200},
		{"lista JSON", con(200, "application/json", `[1]`), 200},
		{"200 que dice ser JSON", de(200, "application/json"), 200},
		{"data con 5xx sin errors", con(500, "application/json", `{"data":{"a":1}}`), 500},
		{"GraphQL con 4xx", con(422, "application/graphql-response+json", errores), 0},
		{"JSON con 5xx sin errors", con(500, "application/json", `{"detalle":"interno"}`), 500},
		{"5xx que dice ser JSON", de(500, "application/json"), 500},
		{"sin respuesta", nil, 502},
		{"problem+json", de(503, "application/problem+json"), 503},
		{"texto", de(500, "text/plain"), 500},
		{"sin tipo", de(200, ""), 200},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			got := (&Modulo{}).OnOriginResponse(c.resp, ctxOrigen{err: errors.New("dial tcp: rechazada")})
			if c.estado == 0 {
				if got != nil {
					t.Fatalf("cambió la respuesta: %d", got.StatusCode)
				}
				if b, _ := io.ReadAll(c.resp.Body); len(b) == 0 {
					t.Fatal("se perdió el cuerpo original")
				}
				return
			}
			b, _ := io.ReadAll(got.Body)
			if got.StatusCode != c.estado || string(b) != errorSubgrafo {
				t.Fatalf("%d %s", got.StatusCode, b)
			}
		})
	}
}
