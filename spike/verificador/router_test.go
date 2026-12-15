package verificador

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nats-io/nats.go"
)

// ---------- (a) modo archivo ----------

func TestA_ModoArchivo(t *testing.T) {
	soloFase(t, "base")
	r, err := http.Get(routerURL + "/health")
	if err != nil || r.StatusCode != 200 {
		t.Fatalf("health: %v %v", err, r)
	}
	tk := cargarTokens(t)
	res := consulta(t, tk.A, `{ productos(tamano: 2) { total items { id nombre existencias } } }`)
	if res.Estado != 200 || len(res.Errors) > 0 {
		t.Fatalf("consulta federada: %d %s", res.Estado, res.Cuerpo)
	}
	t.Logf("supergrafo local servido; consulta federada (productos Go + existencias Rust): %s", res.Cuerpo)
}

// ---------- (c) JWT / JWKS en HTTP ----------

func TestC_JWT_HTTP(t *testing.T) {
	soloFase(t, "base")
	tk := cargarTokens(t)
	q := `{ yo { tenantId sub } }`
	casos := []struct {
		nombre, token string
		estado        int
	}{
		{"sin token", "", 401},
		{"token basura", "abc.def.ghi", 401},
		{"firmado con clave fuera del JWKS", tokenEmisor(t, "exp=300&clave=ajena&tenant="+tk.TenantA), 401},
		{"otra audiencia", tokenEmisor(t, "exp=300&aud=otra-api&tenant="+tk.TenantA), 401},
		{"expirado", tokenEmisor(t, "exp=-120&tenant="+tk.TenantA), 401},
		{"emisor de prueba válido", tokenEmisor(t, "exp=300&tenant="+tk.TenantA), 200},
		{"Keycloak A", tk.A, 200},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			r := consulta(t, c.token, q)
			if r.Estado != c.estado {
				t.Fatalf("estado %d, se esperaba %d: %s", r.Estado, c.estado, r.Cuerpo)
			}
			t.Logf("%d %s", r.Estado, r.Cuerpo)
		})
	}
	// Propagación: el subgrafo recibe el mismo Authorization (eco del tenant del token)
	r := consulta(t, tk.B, q)
	yo, _ := r.Data["yo"].(map[string]any)
	if yo["tenantId"] != tk.TenantB {
		t.Fatalf("propagación de Authorization: %s", r.Cuerpo)
	}
}

// ---------- (c) WebSocket: connection_init ----------

func TestC_WS_ConnectionInit(t *testing.T) {
	soloFase(t, "base")
	tk := cargarTokens(t)
	// Comportamiento de Cosmo 0.386.0 con from_initial_payload: responde connection_ack, valida el token
	// DESPUÉS y, si no sirve, envía un mensaje `error` y cierra. La prueba exige que la conexión quede
	// inutilizable (sin datos) y registra el código de cierre (H-GQL-02 pide 4401).
	for nombre, tok := range map[string]string{"sin token": "", "token basura": "abc.def.ghi",
		"expirado": tokenEmisor(t, "exp=-120&tenant="+tk.TenantA)} {
		t.Run(nombre, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			w, err := abrirWS(ctx, tok)
			if err != nil {
				t.Logf("rechazado en connection_init: %v (status %d)", err, websocket.CloseStatus(err))
				return
			}
			_ = w.suscribir(ctx, "1", "v1", "id")
			var tipos []string
			for {
				m, err := w.leer(ctx)
				if err != nil {
					t.Logf("tras connection_ack: mensajes %v; cierre %v (status %d)", tipos, err, websocket.CloseStatus(err))
					if websocket.CloseStatus(err) == -1 && errors.Is(err, context.DeadlineExceeded) {
						t.Fatal("la conexión siguió abierta con un token inválido")
					}
					return
				}
				tipos = append(tipos, m.Type+" "+string(m.Payload))
				if m.Type == "next" && !strings.Contains(string(m.Payload), `"errors"`) {
					t.Fatalf("entregó datos con token inválido: %s", m.Payload)
				}
			}
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	w, err := abrirWS(ctx, tk.A)
	if err != nil {
		t.Fatalf("Keycloak A: %v", err)
	}
	w.cerrar()
}

// ---------- (d) EDFS + aislamiento por tenant ----------

func conectarNATS(t *testing.T) *nats.Conn {
	t.Helper()
	nc, err := nats.Connect(natsURL, nats.Timeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	return nc
}

func publicar(t *testing.T, nc *nats.Conn, subject, id string) {
	t.Helper()
	if err := nc.Publish(subject, []byte(fmt.Sprintf(`{"__typename":"VentaResultado","id":%q}`, id))); err != nil {
		t.Fatal(err)
	}
	_ = nc.Flush()
}

// esperarNext lee hasta un `next` o el vencimiento; devuelve el mensaje (o tipo "" si no llegó nada).
func esperarNext(ctx context.Context, w *conexionWS) (msgWS, error) {
	for {
		m, err := w.leer(ctx)
		if err != nil {
			return msgWS{}, err
		}
		if m.Type != "ping" && m.Type != "pong" {
			return m, nil
		}
	}
}

func TestD_EDFS_AislamientoTenant(t *testing.T) {
	soloFase(t, "base")
	tk := cargarTokens(t)
	nc := conectarNATS(t)
	ctx := context.Background()

	wa, err := abrirWS(ctx, tk.A)
	if err != nil {
		t.Fatal(err)
	}
	defer wa.cerrar()
	wb, err := abrirWS(ctx, tk.B)
	if err != nil {
		t.Fatal(err)
	}
	defer wb.cerrar()
	// Ambos piden la MISMA venta: el subject solo difiere por el tenant del token
	campos := "id estado tenantVisto"
	if err := wa.suscribir(ctx, "1", "v1", campos); err != nil {
		t.Fatal(err)
	}
	if err := wb.suscribir(ctx, "1", "v1", campos); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond) // graphql-transport-ws no confirma la suscripción

	// 1) El subject literal de la plantilla no llega a nadie: el módulo lo reescribió
	publicar(t, nc, "ui._tenant_.ventas.resultado.v1", "v1")
	// 2) Evento de A
	publicar(t, nc, "ui."+tk.TenantA+".ventas.resultado.v1", "v1")

	ca, cancelA := context.WithTimeout(ctx, 3*time.Second)
	m, err := esperarNext(ca, wa)
	cancelA()
	if err != nil || m.Type != "next" {
		t.Fatalf("A no recibió su evento: %v %+v", err, m)
	}
	var p struct {
		Data struct {
			VentaResultado map[string]any `json:"ventaResultado"`
		} `json:"data"`
	}
	_ = json.Unmarshal(m.Payload, &p)
	if p.Data.VentaResultado["tenantVisto"] != tk.TenantA || p.Data.VentaResultado["estado"] != "CONFIRMADA" {
		t.Fatalf("payload de A: %s", m.Payload)
	}
	t.Logf("A recibió: %s", m.Payload)

	cb, cancelB := context.WithTimeout(ctx, 1500*time.Millisecond)
	m, err = esperarNext(cb, wb)
	cancelB()
	if err == nil {
		t.Fatalf("B recibió un evento de A (o la plantilla literal): %+v %s", m, m.Payload)
	}
	// La lectura vencida cierra la conexión en coder/websocket: B se reconecta para el paso 3
	wb2, err := abrirWS(ctx, tk.B)
	if err != nil {
		t.Fatal(err)
	}
	defer wb2.cerrar()
	_ = wb2.suscribir(ctx, "1", "v1", campos)
	time.Sleep(700 * time.Millisecond)
	publicar(t, nc, "ui."+tk.TenantB+".ventas.resultado.v1", "v1")
	cb2, cancelB2 := context.WithTimeout(ctx, 3*time.Second)
	m, err = esperarNext(cb2, wb2)
	cancelB2()
	if err != nil || m.Type != "next" || !strings.Contains(string(m.Payload), tk.TenantB) {
		t.Fatalf("B no recibió su evento: %v %+v %s", err, m, m.Payload)
	}
	t.Logf("B recibió solo el suyo: %s", m.Payload)
}

func TestD_SuscripcionRechazada(t *testing.T) {
	soloFase(t, "base")
	tk := cargarTokens(t)
	casos := map[string]struct{ token, venta string }{
		"token sin tenant (platform-admin)": {tk.Plataforma, "v1"},
		"comodín * en el argumento":         {tk.A, "*"},
		"comodín > en el argumento":         {tk.A, ">"},
	}
	for nombre, c := range casos {
		t.Run(nombre, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			w, err := abrirWS(ctx, c.token)
			if err != nil {
				t.Fatal(err)
			}
			defer w.cerrar()
			_ = w.suscribir(ctx, "1", c.venta, "id")
			m, err := esperarNext(ctx, w)
			if err != nil || m.Type != "error" && !(m.Type == "next" && strings.Contains(string(m.Payload), `"errors"`)) {
				t.Fatalf("se esperaba error de suscripción: %v %+v %s", err, m, m.Payload)
			}
			t.Logf("%s: %s", m.Type, m.Payload)
		})
	}
}

// GQL-NF3 (2 tenants × 100 suscriptores, 1 000 eventos, 0 entregas cruzadas) y GQL-NF4 (p95 < 200 ms).
// Peor caso para el reparto de triggers del router: cada suscriptor de A tiene un gemelo en B con la
// MISMA consulta y la MISMA venta ("carga-<n>"); solo el tenant del token los distingue.
func TestD_Carga_NF3_NF4(t *testing.T) {
	soloFase(t, "base")
	tk := cargarTokens(t)
	nc := conectarNATS(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	const conexPorTenant, subsPorConex, eventos = 10, 10, 1000
	const subsPorTenant = conexPorTenant * subsPorConex
	type tenant struct{ letra, token, id string }
	tenants := []tenant{{"A", tk.A, tk.TenantA}, {"B", tk.B, tk.TenantB}}
	var recibidos, cruzados atomic.Int64
	var mu sync.Mutex
	var latencias []time.Duration
	var wg sync.WaitGroup
	var conexiones []*conexionWS

	for _, tn := range tenants {
		for c := 0; c < conexPorTenant; c++ {
			w, err := abrirWS(ctx, tn.token)
			if err != nil {
				t.Fatal(err)
			}
			conexiones = append(conexiones, w)
			for s := 0; s < subsPorConex; s++ {
				n := c*subsPorConex + s
				if err := w.suscribir(ctx, strconv.Itoa(n), fmt.Sprintf("carga-%d", n), "id"); err != nil {
					t.Fatal(err)
				}
			}
			wg.Add(1)
			go func(w *conexionWS, letra string) {
				defer wg.Done()
				for {
					m, err := w.leer(ctx)
					if err != nil {
						return
					}
					if m.Type != "next" {
						continue
					}
					var p struct {
						Data struct {
							V struct {
								ID string `json:"id"`
							} `json:"ventaResultado"`
						} `json:"data"`
					}
					_ = json.Unmarshal(m.Payload, &p)
					partes := strings.Split(p.Data.V.ID, "|")
					if len(partes) != 3 {
						continue
					}
					recibidos.Add(1)
					if partes[0] != letra {
						cruzados.Add(1)
					}
					if ns, err := strconv.ParseInt(partes[2], 10, 64); err == nil {
						mu.Lock()
						latencias = append(latencias, time.Since(time.Unix(0, ns)))
						mu.Unlock()
					}
				}
			}(w, tn.letra)
		}
	}
	time.Sleep(2 * time.Second) // suscripciones establecidas

	// Evento i: tenant i%2, venta carga-((i/2)%100). Llega a UN suscriptor; su gemelo del otro tenant no debe verlo.
	for i := 0; i < eventos; i++ {
		tn := tenants[i%2]
		venta := fmt.Sprintf("carga-%d", (i/2)%subsPorTenant)
		payload := fmt.Sprintf("%s|%d|%d", tn.letra, i, time.Now().UnixNano())
		if err := nc.Publish("ui."+tn.id+".ventas.resultado."+venta,
			[]byte(fmt.Sprintf(`{"__typename":"VentaResultado","id":%q}`, payload))); err != nil {
			t.Fatal(err)
		}
		if i%20 == 19 {
			_ = nc.Flush()
			time.Sleep(10 * time.Millisecond) // ~2 000 eventos/s
		}
	}
	_ = nc.Flush()
	time.Sleep(3 * time.Second)
	for _, w := range conexiones {
		w.cerrar()
	}
	wg.Wait()

	if cruzados.Load() != 0 {
		t.Fatalf("GQL-NF3: %d entregas cruzadas", cruzados.Load())
	}
	if recibidos.Load() != eventos || len(latencias) == 0 {
		t.Fatalf("recibidos %d de %d", recibidos.Load(), eventos)
	}
	slices.Sort(latencias)
	p95 := latencias[len(latencias)*95/100]
	t.Logf("GQL-NF3: %d eventos, %d suscriptores (2 tenants × %d), 0 cruzados. GQL-NF4: p50 %v, p95 %v, máx %v",
		recibidos.Load(), 2*subsPorTenant, subsPorTenant, latencias[len(latencias)/2], p95, latencias[len(latencias)-1])
	if p95 > 200*time.Millisecond {
		t.Fatalf("GQL-NF4: p95 %v > 200 ms", p95)
	}
}

// ---------- (c) expiración del token en WS y renovación ----------

func TestC_WS_ExpiracionYRenovacion(t *testing.T) {
	soloFase(t, "base")
	tk := cargarTokens(t)
	nc := conectarNATS(t)
	ctx := context.Background()
	tok := tokenEmisor(t, "exp=4&tenant="+tk.TenantA)
	w, err := abrirWS(ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	defer w.cerrar()
	_ = w.suscribir(ctx, "1", "exp1", "id")
	time.Sleep(700 * time.Millisecond)
	publicar(t, nc, "ui."+tk.TenantA+".ventas.resultado.exp1", "antes")
	c1, cl1 := context.WithTimeout(ctx, 3*time.Second)
	m, err := esperarNext(c1, w)
	cl1()
	if err != nil || m.Type != "next" {
		t.Fatalf("antes de expirar: %v %+v", err, m)
	}
	time.Sleep(5 * time.Second) // el token ya expiró
	publicar(t, nc, "ui."+tk.TenantA+".ventas.resultado.exp1", "despues")
	c2, cl2 := context.WithTimeout(ctx, 3*time.Second)
	m, err = esperarNext(c2, w)
	cl2()
	if err == nil && m.Type == "next" && !strings.Contains(string(m.Payload), `"errors"`) {
		t.Fatalf("tras expirar siguió entregando datos: %s", m.Payload)
	}
	t.Logf("tras expirar: tipo=%q err=%v payload=%s", m.Type, err, m.Payload)

	// Renovación: reconectar con un token nuevo (el protocolo no admite cambiar el token en caliente)
	tok2 := tokenEmisor(t, "exp=300&tenant="+tk.TenantA)
	w2, err := abrirWS(ctx, tok2)
	if err != nil {
		t.Fatal(err)
	}
	defer w2.cerrar()
	_ = w2.suscribir(ctx, "1", "exp1", "id")
	time.Sleep(700 * time.Millisecond)
	publicar(t, nc, "ui."+tk.TenantA+".ventas.resultado.exp1", "renovado")
	c3, cl3 := context.WithTimeout(ctx, 3*time.Second)
	m, err = esperarNext(c3, w2)
	cl3()
	if err != nil || m.Type != "next" || !strings.Contains(string(m.Payload), "renovado") {
		t.Fatalf("tras reconectar: %v %+v", err, m)
	}
}

// Control (FASE=sinexpiracion): sin el módulo, el router sigue entregando tras expirar el token.
func TestC_WS_SinModuloSigueEntregando(t *testing.T) {
	soloFase(t, "sinexpiracion")
	tk := cargarTokens(t)
	nc := conectarNATS(t)
	ctx := context.Background()
	w, err := abrirWS(ctx, tokenEmisor(t, "exp=3&tenant="+tk.TenantA))
	if err != nil {
		t.Fatal(err)
	}
	defer w.cerrar()
	_ = w.suscribir(ctx, "1", "exp2", "id")
	time.Sleep(4 * time.Second) // el token ya expiró
	publicar(t, nc, "ui."+tk.TenantA+".ventas.resultado.exp2", "vencido")
	c, cl := context.WithTimeout(ctx, 3*time.Second)
	defer cl()
	m, err := esperarNext(c, w)
	if err != nil || m.Type != "next" {
		t.Fatalf("se esperaba entrega (control): %v %+v", err, m)
	}
	t.Logf("HALLAZGO: sin el módulo, entrega con token vencido: %s", m.Payload)
}

// ---------- (e) operaciones persistidas ----------

const opCatalogo = `query Catalogo_Listado { productos(tamano: 5) { total items { id nombre existencias } } }`

func persistida(t *testing.T, token, hash string) respuesta {
	return post(t, token, map[string]any{
		"operationName": "Catalogo_Listado",
		"extensions":    map[string]any{"persistedQuery": map[string]any{"version": 1, "sha256Hash": hash}},
	})
}

func TestE_Persistidas_Base(t *testing.T) {
	soloFase(t, "base")
	tk := cargarTokens(t)
	r := persistida(t, tk.A, hashOp(opCatalogo))
	if r.Estado != 200 || len(r.Errors) > 0 || r.Data["productos"] == nil {
		t.Fatalf("persistida: %d %s", r.Estado, r.Cuerpo)
	}
	r = persistida(t, tk.A, strings.Repeat("0", 64))
	if len(r.Errors) == 0 {
		t.Fatalf("hash desconocido debería fallar: %s", r.Cuerpo)
	}
	t.Logf("hash desconocido: %d %s", r.Estado, r.Cuerpo)
	r = consulta(t, tk.A, `{ productos(tamano: 1) { total } }`)
	if r.Estado != 200 {
		t.Fatalf("no persistida en base (permitida): %d %s", r.Estado, r.Cuerpo)
	}
}

func TestE_Persistidas_Prod(t *testing.T) {
	soloFase(t, "prod")
	tk := cargarTokens(t)
	r := persistida(t, tk.A, hashOp(opCatalogo))
	if r.Estado != 200 || len(r.Errors) > 0 {
		t.Fatalf("persistida en prod: %d %s", r.Estado, r.Cuerpo)
	}
	r = consulta(t, tk.A, `{ productos(tamano: 1) { total } }`)
	t.Logf("no persistida en prod (status_codes=September2026): %d %s", r.Estado, r.Cuerpo)
	if r.Estado < 400 || r.Estado >= 500 {
		t.Fatalf("no persistida en prod: se esperaba 4xx, llegó %d", r.Estado)
	}
	if r.Estado != 400 {
		t.Logf("HALLAZGO: Cosmo responde %d, no 400 (H-GQL-03)", r.Estado)
	}
	// Introspección apagada (enviada como persistida no aplica: se prueba como consulta normal → bloqueada)
	r = consulta(t, tk.A, `{ __schema { types { name } } }`)
	t.Logf("introspección en prod: %d %s", r.Estado, r.Cuerpo)
	if r.Estado == 200 && len(r.Errors) == 0 {
		t.Fatal("introspección habilitada en prod")
	}
}

// ---------- (f) límites ----------

// profundidad(n): producto(1) > categoria(2) > padre … > id(n)
func profundidad(n int) string {
	q := "id"
	for i := 0; i < n-3; i++ {
		q = "padre { " + q + " }"
	}
	return `{ producto(id: "p1") { categoria { ` + q + ` } } }`
}

// 10 alias de una lista con 3 niveles anidados: con estimated_list_size 20 supera el umbral de 500.
func costoAlto() string {
	var b strings.Builder
	b.WriteString("{ ")
	for i := 0; i < 10; i++ {
		fmt.Fprintf(&b, "l%d: productos { items { id categoria { padre { padre { id } } } } } ", i)
	}
	b.WriteString("}")
	return b.String()
}

func aliases(n int) string {
	var b strings.Builder
	b.WriteString("{ ")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "a%d: yo { sub } ", i)
	}
	b.WriteString("}")
	return b.String()
}

func TestF_Limites(t *testing.T) {
	soloFase(t, "base")
	tk := cargarTokens(t)
	casos := []struct {
		nombre string
		q      string
		ok     bool
	}{
		{"profundidad 10", profundidad(10), true},
		{"profundidad 11", profundidad(11), false},
		{"30 alias raíz", aliases(30), true},
		{"31 alias raíz", aliases(31), false},
		{"costo bajo", `{ productos(tamano: 5) { items { id nombre } } }`, true},
		{"costo alto", costoAlto(), false},
	}
	for _, c := range casos {
		t.Run(c.nombre, func(t *testing.T) {
			r := consulta(t, tk.A, c.q)
			paso := r.Estado == 200 && len(r.Errors) == 0
			t.Logf("%d costo estimado=%s %s", r.Estado, r.Cab.Get("X-WG-Cost-Estimated"), recortar(r.Cuerpo))
			if paso != c.ok {
				t.Fatalf("se esperaba ok=%v", c.ok)
			}
		})
	}
	t.Run("cuerpo > 1MB", func(t *testing.T) {
		b := []byte(`{"query":"{ yo { sub } }","variables":{"x":"` + strings.Repeat("a", 1100*1024) + `"}}`)
		r := postCrudo(t, tk.A, b)
		t.Logf("%d %s", r.Estado, recortar(r.Cuerpo))
		if r.Estado != 413 {
			t.Fatalf("se esperaba 413, llegó %d", r.Estado)
		}
	})
	t.Run("cuerpo de 100KB (pasa: el router no baja de 1MB; 64KB se aplica en Traefik)", func(t *testing.T) {
		b := []byte(`{"query":"{ yo { sub } }","variables":{"x":"` + strings.Repeat("a", 100*1024) + `"}}`)
		r := postCrudo(t, tk.A, b)
		if r.Estado != 200 {
			t.Fatalf("%d %s", r.Estado, recortar(r.Cuerpo))
		}
	})
}

func recortar(s string) string {
	if len(s) > 400 {
		return s[:400] + "…"
	}
	return s
}

// ---------- (g) errores y timeouts ----------

var prohibidos = []string{"SELECT", "pq:", "stacktrace", "datos.go", `"sql"`}

// Base: wrapped + omit_extensions → el router oculta todo lo del subgrafo.
func TestG_EnmascaradoErrores(t *testing.T) {
	soloFase(t, "base")
	tk := cargarTokens(t)
	r := consulta(t, tk.A, `{ fallaInterna }`)
	t.Logf("%d %s", r.Estado, r.Cuerpo)
	for _, p := range prohibidos {
		if strings.Contains(r.Cuerpo, p) {
			t.Errorf("la respuesta filtra %q", p)
		}
	}
	if len(r.Errors) == 0 {
		t.Fatal("se esperaba errors[]")
	}
	t.Logf("extensions.code en wrapped+omit_extensions: %v", r.codigos())
}

// Variante pass-through: solo pasan message y extensions.code; el router NO reescribe el mensaje.
func TestG_PassThrough(t *testing.T) {
	soloFase(t, "passthrough")
	tk := cargarTokens(t)
	r := consulta(t, tk.A, `{ fallaInterna }`)
	t.Logf("%d %s", r.Estado, r.Cuerpo)
	for _, p := range []string{"stacktrace", "datos.go", `"sql"`} {
		if strings.Contains(r.Cuerpo, p) {
			t.Errorf("filtró la extensión %q", p)
		}
	}
	if c := r.codigos(); len(c) == 0 || c[0] != "INTERNO" {
		t.Errorf("se esperaba extensions.code=INTERNO del subgrafo, llegó %v", c)
	}
	if strings.Contains(r.Cuerpo, "SELECT") {
		t.Logf("HALLAZGO: en pass-through el mensaje del subgrafo llega tal cual (incluye SQL): el subgrafo debe enmascarar")
	}
}

func TestG_TimeoutSubgrafoYDatosParciales(t *testing.T) {
	soloFase(t, "base")
	tk := cargarTokens(t)
	// lento (productos) y almacenes (existencias) van a subgrafos distintos: el lento cae por timeout,
	// el otro responde (datos parciales)
	r := consulta(t, tk.A, `{ lento almacenes }`)
	t.Logf("%d en %v: %s", r.Estado, r.Dur, r.Cuerpo)
	if r.Dur > 2800*time.Millisecond {
		t.Errorf("no cortó a los 2 s: %v", r.Dur)
	}
	if r.Data == nil || r.Data["almacenes"] == nil || len(r.Errors) == 0 {
		t.Errorf("se esperaban datos parciales + errors[]")
	}
}

func TestG_BatchingEntidades(t *testing.T) {
	soloFase(t, "base")
	tk := cargarTokens(t)
	if _, err := http.Post(existURL+"/conteo/reiniciar", "text/plain", nil); err != nil {
		t.Fatal(err)
	}
	r := consulta(t, tk.A, `{ productos(tamano: 20) { items { id existencias } } }`)
	if r.Estado != 200 || len(r.Errors) > 0 {
		t.Fatalf("%s", r.Cuerpo)
	}
	res, err := http.Get(existURL + "/conteo")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var c struct {
		Peticiones int   `json:"peticiones"`
		Lotes      []int `json:"lotes"`
	}
	_ = json.NewDecoder(res.Body).Decode(&c)
	t.Logf("existencias: %d petición(es) _entities, lotes DataLoader %v", c.Peticiones, c.Lotes)
	if c.Peticiones != 1 || len(c.Lotes) != 1 || c.Lotes[0] != 20 {
		t.Fatalf("GQL-R2: se esperaba 1 petición con 1 lote de 20")
	}
}

func TestIntrospeccion_Base(t *testing.T) {
	soloFase(t, "base")
	tk := cargarTokens(t)
	r := consulta(t, tk.A, `{ __schema { queryType { name } } }`)
	if r.Estado != 200 || len(r.Errors) > 0 {
		t.Fatalf("introspección en base (local/staging): %d %s", r.Estado, r.Cuerpo)
	}
}

// ---------- deadline global (FASE=global) ----------

func TestGlobal_Deadline(t *testing.T) {
	soloFase(t, "global")
	tk := cargarTokens(t)
	r := consulta(t, tk.A, `{ lento }`)
	t.Logf("%d en %v: %s", r.Estado, r.Dur, r.Cuerpo)
	if r.Dur > 2*time.Second || len(r.Errors) == 0 {
		t.Fatalf("el deadline global de 1 s no cortó (subgrafo con 10 s)")
	}
}
