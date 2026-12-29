package integracion

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/golang-jwt/jwt/v5"
)

const qHora = `{ horaServidor }`

// H-GQL-02: el router valida el JWT por su cuenta, aunque la petición no pase por ForwardAuth.
func TestJWT(t *testing.T) {
	poner := func(k string, v any) func(jwt.MapClaims) { return func(c jwt.MapClaims) { c[k] = v } }
	casos := []struct {
		nombre, token string
		estado        int
	}{
		{"válido", token(t, nil), 200},
		{"sin token", "", 401},
		{"basura", "abc.def.ghi", 401},
		{"expirado", token(t, poner("exp", time.Now().Add(-2*time.Minute).Unix())), 401},
		{"otra audiencia", token(t, poner("aud", "otra-api")), 401},
		{"otro emisor", token(t, poner("iss", "https://auth.otro/realms/sisventas")), 401},
		{"clave ajena con el mismo kid", firmar(t, jwt.SigningMethodRS256, claveAjena, nil), 401},
		{"HS256", firmar(t, jwt.SigningMethodHS256, []byte("clave"), nil), 401},
		{"alg none", firmar(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, nil), 401},
	}
	for _, c := range casos {
		for _, r := range []*router{local, prod} {
			t.Run(r.nombre+"/"+c.nombre, func(t *testing.T) {
				antes := subgrafos.total()
				cuerpo, _ := json.Marshal(map[string]any{"query": opPersistida, "extensions": map[string]any{
					"persistedQuery": map[string]any{"version": 1, "sha256Hash": sha(opPersistida)}}})
				res := r.enviar(t, c.token, cuerpo, nil)
				if res.Estado != c.estado {
					t.Fatalf("estado %d, se esperaba %d: %s", res.Estado, c.estado, res.Cuerpo)
				}
				if c.estado == 401 && subgrafos.total() != antes {
					t.Fatal("la petición llegó a un subgrafo")
				}
			})
		}
	}
}

func TestPropagacion(t *testing.T) {
	tok := token(t, nil)
	b, _ := json.Marshal(map[string]any{"query": qHora})
	const traza, padre = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	res := local.enviar(t, tok, b, map[string]string{
		"traceparent": "00-" + traza + "-" + padre + "-01", "Cookie": "sesion=1", "X-Tenant-Id": "falso"})
	if res.Estado != 200 {
		t.Fatalf("%d %s", res.Estado, res.Cuerpo)
	}
	cab := subgrafos.cabeceras("organizacion")
	if cab.Get("Authorization") != "Bearer "+tok {
		t.Error("el subgrafo no recibió el Authorization del cliente")
	}
	if cab.Get("Cookie") != "" || cab.Get("X-Tenant-Id") != "" {
		t.Errorf("el subgrafo recibió otras cabeceras del cliente: %v", cab)
	}
	// Misma traza, pero el padre es el tramo del router (H-GQL-05).
	tp := strings.Split(cab.Get("traceparent"), "-")
	if len(tp) != 4 || tp[1] != traza || tp[2] == padre {
		t.Errorf("traceparent en el subgrafo: %q", cab.Get("traceparent"))
	}
}

// H-GQL-03 en producción (R164, R525).
func TestProduccion(t *testing.T) {
	tok := token(t, nil)
	persistida := func(hash string) []byte {
		b, _ := json.Marshal(map[string]any{"extensions": map[string]any{
			"persistedQuery": map[string]any{"version": 1, "sha256Hash": hash}}})
		return b
	}
	if res := prod.enviar(t, tok, persistida(sha(opPersistida)), nil); res.Estado != 200 || res.Data["horaServidor"] == nil {
		t.Errorf("persistida: %d %s", res.Estado, res.Cuerpo)
	}
	// Cosmo responde 200 (protocolo de APQ), no 403, pero no ejecuta nada (P-GQL-10).
	antes := subgrafos.total()
	if res := prod.enviar(t, tok, persistida(sha("otra")), nil); res.codigos() != "PERSISTED_QUERY_NOT_FOUND" || res.Data != nil {
		t.Errorf("hash desconocido: %d %s", res.Estado, res.Cuerpo)
	}
	for nombre, q := range map[string]string{
		"no persistida":              `{ horaServidor }`,
		"introspección __schema":     `{ __schema { types { name } } }`,
		"introspección __type":       `{ __type(name: "Query") { name } }`,
		"persistida con un cambio":   opPersistida + " ",
		"persistida con otro nombre": "query Otra { horaServidor }",
	} {
		if res := prod.consultar(t, tok, q); res.Estado != 403 || res.Data != nil {
			t.Errorf("%s: %d %s, se esperaba 403", nombre, res.Estado, res.Cuerpo)
		}
	}
	// Un hash conocido no sirve para colar otra consulta.
	b, _ := json.Marshal(map[string]any{"query": `{ __typename }`, "extensions": map[string]any{
		"persistedQuery": map[string]any{"version": 1, "sha256Hash": sha(opPersistida)}}})
	if res := prod.enviar(t, tok, b, nil); strings.Contains(res.Cuerpo, "__typename") {
		t.Errorf("hash conocido con otra consulta: %d %s", res.Estado, res.Cuerpo)
	}
	if n := subgrafos.total() - antes; n > 0 {
		t.Errorf("%d peticiones a subgrafos por operaciones no admitidas", n)
	}
}

func TestIntrospeccionLocal(t *testing.T) {
	if res := local.consultar(t, token(t, nil), `{ __type(name: "Query") { name } }`); res.Estado != 200 || res.Data["__type"] == nil {
		t.Fatalf("%d %s", res.Estado, res.Cuerpo)
	}
}

func TestLimites(t *testing.T) {
	tok := token(t, nil)
	// producto > (unidadBase > producto)… sin listas: solo crece la profundidad.
	profunda := func(n int) string {
		campos := []string{"producto(id: \"x\")"}
		for i := 1; i < n-1; i++ {
			campos = append(campos, []string{"producto", "unidadBase"}[i%2])
		}
		return "{ " + strings.Join(campos, " { ") + " { id" + strings.Repeat(" }", n)
	}
	alias := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, " a%d: horaServidor", i)
		}
		return "{" + b.String() + " }"
	}
	anidados := func(n int) string {
		return "{ producto(id: \"x\") " + strings.ReplaceAll(alias(n), "horaServidor", "nombre") + " }"
	}
	casos := []struct {
		nombre, q string
		estado    int
		mensaje   string
	}{
		{"profundidad 10", profunda(10), 200, ""},
		{"profundidad 11", profunda(11), 400, "depth"},
		{"30 alias", alias(30), 200, ""},
		{"31 alias", alias(31), 400, "alias"},
		{"30 alias anidados", anidados(30), 200, ""},
		{"31 alias anidados", anidados(31), 400, "too_many_aliases"},
		{"31 alias entre la raíz y un fragmento", "{ r: producto(id: \"x\") { ...f } } fragment f on Producto " + strings.ReplaceAll(alias(30), "horaServidor", "nombre"), 400, "too_many_aliases"},
		{"búsqueda de Nueva venta", `{ productos(buscar: "a", tamano: 20) { total items { id codigo nombre activo categoria { nombre } marca { nombre }
			unidadBase { id unidadMedida { abreviatura } } promocionVigente { nombre tipo }
			unidades { id factor codigoBarras unidadMedida { abreviatura } precio { valorUnitario precioConImpuesto lista { nombre } } } } } }`, 200, ""},
		{"costo de 2 niveles de listas", `{ productos { items { unidades { producto { unidades { id factor } } } } } }`, 400, "cost"},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			res := local.consultar(t, tok, c.q)
			if res.Estado != c.estado || !strings.Contains(strings.ToLower(res.Cuerpo), c.mensaje) {
				t.Fatalf("%d %s, se esperaba %d %q", res.Estado, res.Cuerpo, c.estado, c.mensaje)
			}
		})
	}
	t.Run("cuerpo de más de 1 MB", func(t *testing.T) {
		res := local.consultar(t, tok, "{ horaServidor } #"+strings.Repeat("x", 1<<20))
		if res.Estado != http.StatusRequestEntityTooLarge {
			t.Fatalf("%d %.200s", res.Estado, res.Cuerpo)
		}
	})
	// Traefik cuenta los 64 KB comprimidos: aquí no se descomprime.
	t.Run("gzip", func(t *testing.T) {
		var z bytes.Buffer
		w := gzip.NewWriter(&z)
		_, _ = w.Write([]byte(`{"query":"{ horaServidor }"}`))
		_ = w.Close()
		if res := local.enviar(t, tok, z.Bytes(), map[string]string{"Content-Encoding": "gzip"}); res.Estado != http.StatusBadRequest {
			t.Fatalf("%d %.200s", res.Estado, res.Cuerpo)
		}
	})
}

// H-GQL-03 y H-GQL-05: cortes, datos parciales y errores sin detalles internos.
func TestErroresDeSubgrafos(t *testing.T) {
	t.Parallel()
	tok := token(t, nil)
	casos := []struct {
		nombre   string
		r        *router
		q        string
		codigo   string
		parcial  bool // horaServidor llega igual
		min, max time.Duration
	}{
		{"error de negocio con datos parciales", local, `{ horaServidor cliente(id: "x") { id } }`, "SIN_PERMISO", true, 0, time.Second},
		{"error interno", local, `{ clientesVarios { id } }`, "ERROR_INTERNO", false, 0, time.Second},
		{"HTTP 500 con texto", local, `{ politicaDescuento { rol } }`, "DOWNSTREAM_SERVICE_ERROR", false, 0, time.Second},
		{"200 que no es GraphQL", local, `{ tasasImpuesto { id } }`, "DOWNSTREAM_SERVICE_ERROR", false, 0, time.Second},
		{"corte a los 2 s", local, `{ horaServidor productoPorCodigoBarras(codigo: "1") { id } }`, "DOWNSTREAM_SERVICE_ERROR", true, 1900 * time.Millisecond, 3 * time.Second},
		{"corte global", corto, `{ productoPorCodigoBarras(codigo: "1") { id } }`, "DOWNSTREAM_SERVICE_ERROR", false, 900 * time.Millisecond, 1800 * time.Millisecond},
		{"subgrafo caído", corto, `{ horaServidor }`, "DOWNSTREAM_SERVICE_ERROR", false, 0, time.Second},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			t.Parallel()
			res := c.r.consultar(t, tok, c.q)
			t.Logf("%d en %v: %s", res.Estado, res.Dur.Round(time.Millisecond), res.Cuerpo)
			if len(res.Errors) == 0 {
				t.Fatal("sin errors[]")
			}
			if c.codigo != "" && res.codigos() != c.codigo {
				t.Errorf("códigos %q, se esperaba %q", res.codigos(), c.codigo)
			}
			if c.parcial != (res.Data["horaServidor"] != nil) {
				t.Errorf("datos parciales = %v, se esperaba %v", !c.parcial, c.parcial)
			}
			if res.Dur < c.min || res.Dur > c.max {
				t.Errorf("tardó %v, se esperaba entre %v y %v", res.Dur, c.min, c.max)
			}
			for _, x := range []string{"sql", "secreta", "stacktrace", "main.go", "hunter2", "panic", "127.0.0.1", "dial tcp", "Subgraph"} {
				if strings.Contains(res.Cuerpo, x) {
					t.Errorf("la respuesta deja ver %q", x)
				}
			}
		})
	}
}

// La causa que no ve el cliente sí queda en el log.
func TestCausaEnElLog(t *testing.T) {
	corto.consultar(t, token(t, nil), qHora)
	causa := func() bool {
		for l := range strings.Lines(corto.log.String()) {
			if strings.Contains(l, "subgrafo sin respuesta GraphQL") && strings.Contains(l, "dial tcp") {
				return true
			}
		}
		return false
	}
	for lim := time.Now().Add(5 * time.Second); !causa(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(lim) {
			t.Fatal("el log no dice por qué falló el subgrafo")
		}
	}
}

// El plan y la traza de Cosmo mostrarían las URL y las consultas a los subgrafos.
func TestSinDepuracion(t *testing.T) {
	b, _ := json.Marshal(map[string]any{"query": qHora})
	res := local.enviar(t, token(t, nil), b, map[string]string{
		"X-WG-Trace": "true", "X-WG-Include-Query-Plan": "true", "X-WG-Skip-Loader": "true"})
	if res.Estado != 200 || strings.Contains(res.Cuerpo, "extensions") {
		t.Fatalf("%d %s", res.Estado, res.Cuerpo)
	}
	for _, ruta := range []string{"/", "/playground", "/metrics", "/debug/pprof/"} {
		r, err := http.Get("http://" + local.dir + ruta)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, se esperaba 404", ruta, r.StatusCode)
		}
	}
}

// La URL no cuenta para los 64 KB de Traefik y queda en los logs: solo POST.
func TestSoloPOST(t *testing.T) {
	antes := subgrafos.total()
	u := "http://" + local.dir + "/graphql?" + url.Values{"query": {`{ clientes(buscar: "DNI45678912") { total } }`},
		"variables": {`{"x":"DNI45678912"}`}, "extensions": {`{"x":"DNI45678912"}`}, "operationName": {"DNI45678912"}}.Encode()
	pedir := func(metodo, cuerpo string, cab map[string]string) *http.Response {
		req, err := http.NewRequestWithContext(t.Context(), metodo, u, strings.NewReader(cuerpo))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token(t, nil))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "prueba-solo-post")
		for k, v := range cab {
			req.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res
	}
	for _, cab := range []map[string]string{nil, {"Upgrade": "websocket"}} {
		if res := pedir(http.MethodGet, "", cab); res.StatusCode != http.StatusMethodNotAllowed || res.Header.Get("Allow") != http.MethodPost {
			t.Errorf("GET %v = %d, Allow %q; se esperaba 405", cab, res.StatusCode, res.Header.Get("Allow"))
		}
	}
	if subgrafos.total() != antes {
		t.Error("una consulta por GET llegó a un subgrafo")
	}
	// Con POST vale el cuerpo; la URL no se usa, pero Cosmo la registra.
	if res := pedir(http.MethodPost, `{"query":"{ horaServidor }"}`, nil); res.StatusCode != http.StatusOK {
		t.Errorf("POST con parámetros en la URL = %d", res.StatusCode)
	}
	registrada := func() bool { return strings.Contains(local.log.String(), "prueba-solo-post") }
	for lim := time.Now().Add(5 * time.Second); !registrada() && time.Now().Before(lim); {
		time.Sleep(50 * time.Millisecond)
	}
	if !registrada() || strings.Contains(local.log.String(), "45678912") {
		t.Errorf("registrada = %v; el log no debe tener el texto de la consulta", registrada())
	}
}

// ---------- WebSocket ----------

type msgWS struct {
	ID      string          `json:"id,omitempty"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// sesionWS abre, manda connection_init y una consulta, y devuelve los mensajes hasta el
// cierre o hasta que la consulta termina.
func sesionWS(t *testing.T, r *router, init map[string]any, q string) (msgs []msgWS, cierre error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, res, err := websocket.Dial(ctx, "ws://"+r.dir+"/graphql", &websocket.DialOptions{Subprotocols: []string{"graphql-transport-ws"}})
	if err != nil {
		t.Fatalf("abrir el WebSocket: %v", err)
	}
	if res.Body != nil {
		defer func() { _ = res.Body.Close() }()
	}
	defer func() { _ = c.CloseNow() }()
	p, _ := json.Marshal(init)
	if err := wsjson.Write(ctx, c, msgWS{Type: "connection_init", Payload: p}); err != nil {
		return nil, err
	}
	p, _ = json.Marshal(map[string]any{"query": q})
	_ = wsjson.Write(ctx, c, msgWS{ID: "1", Type: "subscribe", Payload: p})
	for {
		var m msgWS
		if err := wsjson.Read(ctx, c, &m); err != nil {
			if ctx.Err() != nil {
				t.Fatalf("la conexión siguió abierta sin responder; mensajes %+v", msgs)
			}
			return msgs, err
		}
		msgs = append(msgs, m)
		if m.ID == "1" && m.Type != "next" {
			return msgs, nil
		}
	}
}

func recibioDatos(msgs []msgWS) bool {
	for _, m := range msgs {
		if m.Type == "next" && strings.Contains(string(m.Payload), "2026-12-28") {
			return true
		}
	}
	return false
}

func TestWebSocketToken(t *testing.T) {
	msgs, err := sesionWS(t, local, map[string]any{"Authorization": "Bearer " + token(t, nil)}, qHora)
	if err != nil || !recibioDatos(msgs) {
		t.Fatalf("token válido: %+v, %v", msgs, err)
	}
	for nombre, init := range map[string]map[string]any{
		"sin token": {},
		"basura":    {"Authorization": "Bearer abc.def.ghi"},
		"expirado": {"Authorization": "Bearer " + token(t, func(c jwt.MapClaims) {
			c["exp"] = time.Now().Add(-2 * time.Minute).Unix()
		})},
		"clave ajena": {"Authorization": "Bearer " + firmar(t, jwt.SigningMethodRS256, claveAjena, nil)},
	} {
		t.Run(nombre, func(t *testing.T) {
			antes := subgrafos.total()
			msgs, err := sesionWS(t, local, init, qHora)
			if err == nil || recibioDatos(msgs) || subgrafos.total() != antes {
				t.Fatalf("se esperaba error y cierre sin datos (R163): %+v, %v", msgs, err)
			}
		})
	}
}

// Sin token no se puede dejar una conexión abierta: Cosmo espera connection_init 5 s. El
// mensaje de error que manda antes de cerrar no lleva las direcciones internas.
func TestWebSocketSinInit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
	defer cancel()
	c, res, err := websocket.Dial(ctx, "ws://"+local.dir+"/graphql", &websocket.DialOptions{Subprotocols: []string{"graphql-transport-ws"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Body != nil {
		defer func() { _ = res.Body.Close() }()
	}
	defer func() { _ = c.CloseNow() }()
	var recibido strings.Builder
	for err == nil {
		var b []byte
		_, b, err = c.Read(ctx)
		recibido.Write(b)
	}
	if ctx.Err() != nil {
		t.Fatalf("la conexión sigue abierta: %v", err)
	}
	if host, _, _ := net.SplitHostPort(local.dir); strings.Contains(recibido.String()+err.Error(), host) {
		t.Fatalf("muestra direcciones internas: %s; %v", recibido.String(), err)
	}
}

// Los límites valen igual por WebSocket.
func TestWebSocketLimites(t *testing.T) {
	aut := map[string]any{"Authorization": "Bearer " + token(t, nil)}
	if msgs, _ := sesionWS(t, prod, aut, qHora); recibioDatos(msgs) {
		t.Errorf("producción ejecutó una operación no persistida: %+v", msgs)
	}
	if msgs, _ := sesionWS(t, local, aut, `{ productos { items { unidades { producto { unidades { id } } } } } }`); len(msgs) == 0 || msgs[len(msgs)-1].Type != "error" {
		t.Errorf("costo: %+v", msgs)
	}
	antes := subgrafos.total()
	anidados := "{ producto(id: \"x\") {"
	for i := range 31 {
		anidados += fmt.Sprintf(" a%d: nombre", i)
	}
	if msgs, _ := sesionWS(t, local, aut, anidados+" } }"); !strings.Contains(fmt.Sprintf("%s", msgs), "TOO_MANY_ALIASES") || subgrafos.total() != antes {
		t.Errorf("31 alias anidados: %s", msgs)
	}
	// Corte global (1 s en este router), menor que el del subgrafo (2 s).
	ini := time.Now()
	msgs, err := sesionWS(t, corto, aut, `{ productoPorCodigoBarras(codigo: "1") { id } }`)
	if d := time.Since(ini); err != nil || d > 1800*time.Millisecond || !strings.Contains(fmt.Sprintf("%s", msgs), "DOWNSTREAM_SERVICE_ERROR") {
		t.Errorf("corte global por WebSocket en %v: %s, %v", d, msgs, err)
	}
	con := func(n int) map[string]any {
		return map[string]any{"Authorization": aut["Authorization"], "relleno": strings.Repeat("x", n)}
	}
	if msgs, err := sesionWS(t, local, con(60_000), qHora); err != nil || !recibioDatos(msgs) {
		t.Errorf("connection_init de 60 KB: %v", err)
	}
	if msgs, err := sesionWS(t, local, con(66_000), qHora); err == nil || len(msgs) > 0 {
		t.Errorf("connection_init de más de 64 KB: %+v, %v; se esperaba el cierre", msgs, err)
	}
	if msgs, err := sesionWS(t, local, aut, qHora+" #"+strings.Repeat("x", 66_000)); err == nil || recibioDatos(msgs) {
		t.Errorf("operación de más de 64 KB: %v; se esperaba el cierre", err)
	}
}

// ---------- supergrafo ----------

func TestSupergrafoFijado(t *testing.T) {
	lock, err := os.ReadFile("../../supergrafo.lock")
	if err != nil {
		t.Fatal(err)
	}
	grafo, err := os.ReadFile("../../grafo/supergrafo.json")
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(grafo)
	if !strings.Contains(string(lock), "sha256="+hex.EncodeToString(h[:])+"\n") {
		t.Fatal("grafo/supergrafo.json no es el de supergrafo.lock: `task supergrafo:actualizar VERSION=vX.Y.Z`")
	}
}
