// Verificador del spike 13 T1: pruebas automatizadas de (a)–(g) contra el compose del spike.
// Corre DENTRO de la red del compose (servicio `verificador`), por eso usa nombres de servicio.
// FASE=base|prod|global elige el grupo de pruebas según la config con la que arrancó el router.
package verificador

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

var (
	routerURL = env("ROUTER_URL", "http://router:3002")
	wsURL     = strings.Replace(routerURL, "http", "ws", 1) + "/graphql"
	natsURL   = env("NATS_URL", "nats://nats-spike:4222")
	emisorURL = env("EMISOR_URL", "http://emisor:9000")
	existURL  = env("EXISTENCIAS_URL", "http://existencias:8080")
	fase      = env("FASE", "base")
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func soloFase(t *testing.T, f string) {
	t.Helper()
	if fase != f {
		t.Skipf("solo en FASE=%s (actual %s)", f, fase)
	}
}

// Tokens reales de Keycloak (pruebas/tokens.js)
type tokensKC struct {
	A, B, Plataforma, TenantA, TenantB, Iss string
}

func cargarTokens(t *testing.T) tokensKC {
	t.Helper()
	b, err := os.ReadFile(env("TOKENS", "/salida/tokens.json"))
	if err != nil {
		t.Fatalf("faltan tokens de Keycloak (pruebas/tokens.js): %v", err)
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	k := tokensKC{A: m["a"], B: m["b"], Plataforma: m["plataforma"], TenantA: m["tenantA"], TenantB: m["tenantB"], Iss: m["iss"]}
	if k.A == "" || k.B == "" || k.Plataforma == "" {
		t.Fatal("tokens.json incompleto")
	}
	return k
}

// tokenEmisor firma un token con el emisor de prueba.
func tokenEmisor(t *testing.T, q string) string {
	t.Helper()
	r, err := http.Get(emisorURL + "/firmar?" + q)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return string(b)
}

type respuesta struct {
	Estado int
	Cuerpo string
	Data   map[string]any   `json:"data"`
	Errors []map[string]any `json:"errors"`
	Dur    time.Duration
	Cab    http.Header
}

func (r respuesta) codigos() []string {
	var out []string
	for _, e := range r.Errors {
		if ext, ok := e["extensions"].(map[string]any); ok {
			out = append(out, fmt.Sprint(ext["code"]))
		}
	}
	return out
}

// post envía un cuerpo GraphQL arbitrario.
func post(t *testing.T, token string, cuerpo any) respuesta {
	t.Helper()
	b, _ := json.Marshal(cuerpo)
	return postCrudo(t, token, b)
}

func postCrudo(t *testing.T, token string, b []byte) respuesta {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, routerURL+"/graphql", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	ini := time.Now()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	cuerpo, _ := io.ReadAll(res.Body)
	r := respuesta{Estado: res.StatusCode, Cuerpo: string(cuerpo), Dur: time.Since(ini), Cab: res.Header}
	_ = json.Unmarshal(cuerpo, &r)
	return r
}

func consulta(t *testing.T, token, q string) respuesta {
	t.Helper()
	return post(t, token, map[string]any{"query": q})
}

func hashOp(body string) string {
	h := sha256.Sum256([]byte(body))
	return hex.EncodeToString(h[:])
}

// --- graphql-transport-ws ---

type msgWS struct {
	ID      string          `json:"id,omitempty"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type conexionWS struct {
	c *websocket.Conn
}

// abrirWS abre la conexión y envía connection_init con el token (vacío = sin token).
// Devuelve el primer mensaje del servidor (connection_ack) o el error de cierre.
func abrirWS(ctx context.Context, token string) (*conexionWS, error) {
	c, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{Subprotocols: []string{"graphql-transport-ws"}})
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(1 << 20)
	payload := map[string]any{}
	if token != "" {
		payload["Authorization"] = "Bearer " + token
	}
	pb, _ := json.Marshal(payload)
	if err := wsjson.Write(ctx, c, msgWS{Type: "connection_init", Payload: pb}); err != nil {
		return nil, err
	}
	var m msgWS
	if err := wsjson.Read(ctx, c, &m); err != nil {
		return nil, err
	}
	if m.Type != "connection_ack" {
		return nil, fmt.Errorf("se esperaba connection_ack, llegó %s", m.Type)
	}
	return &conexionWS{c: c}, nil
}

func (w *conexionWS) suscribir(ctx context.Context, id, ventaID, campos string) error {
	p, _ := json.Marshal(map[string]any{
		"query":     fmt.Sprintf("subscription S($v: ID!) { ventaResultado(ventaId: $v) { %s } }", campos),
		"variables": map[string]any{"v": ventaID},
	})
	return wsjson.Write(ctx, w.c, msgWS{ID: id, Type: "subscribe", Payload: p})
}

func (w *conexionWS) leer(ctx context.Context) (msgWS, error) {
	var m msgWS
	err := wsjson.Read(ctx, w.c, &m)
	return m, err
}

func (w *conexionWS) cerrar() { _ = w.c.Close(websocket.StatusNormalClosure, "") }
