package integracion

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/golang-jwt/jwt/v5"
	"github.com/nats-io/nats.go"
)

// Suscripciones (H-GQL-04) con un supergrafo de prueba (../suscripciones) y NATS real: las de
// verdad llegan con el subgrafo dueño (R544).

const cierreVencido websocket.StatusCode = 4403 // R548

// ---------- NATS y router ----------

// natsPrueba es un contenedor con los permisos de plataforma/nats/nats-server.conf para el
// usuario graphql. Conserva sus puertos al reiniciarlo.
type natsPrueba struct {
	id, puerto, monitor string
	nc                  *nats.Conn // usuario emisor: hace de relay
	r                   *router
}

var (
	natsUna sync.Once
	natsRef *natsPrueba
	natsErr error
)

const confNATS = `
listen: 0.0.0.0:4222
http: 0.0.0.0:8222
authorization {
  users: [
    { user: emisor, password: emisor }
    { user: graphql, password: prueba, permissions: { publish: { deny: ">" }, subscribe: { allow: "ui.>" } } }
  ]
}
`

func docker(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// Sin stderr en la salida: al descargar la imagen, el progreso se mezclaría con el id.
	out, err := exec.CommandContext(ctx, "docker", args...).Output()
	if err != nil {
		var salida *exec.ExitError
		if errors.As(err, &salida) {
			err = fmt.Errorf("%w: %s", err, salida.Stderr)
		}
		return "", fmt.Errorf("docker %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(out)), nil
}

// conNATS levanta, una vez, NATS y un router que sirve las suscripciones.
func conNATS(t *testing.T) *natsPrueba {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil && os.Getenv("CI") == "" {
		t.Skip("sin Docker: las suscripciones necesitan NATS")
	}
	natsUna.Do(func() { natsRef = &natsPrueba{}; natsErr = natsRef.iniciar() })
	if natsErr != nil {
		t.Fatal(natsErr)
	}
	return natsRef
}

func (n *natsPrueba) iniciar() (err error) {
	conf := filepath.Join(carpeta, "nats.conf")
	if err := os.WriteFile(conf, []byte(confNATS), 0o600); err != nil {
		return err
	}
	if n.puerto, err = puertoLibre(); err != nil {
		return err
	}
	if n.monitor, err = puertoLibre(); err != nil {
		return err
	}
	img := os.Getenv("SV_IMG_NATS")
	if img == "" {
		img = "nats:2.15.3-alpine"
	}
	if n.id, err = docker("run", "-d", "--label", "sv-prueba=graphql-router", "-p", "127.0.0.1:"+n.puerto+":4222",
		"-p", "127.0.0.1:"+n.monitor+":8222", "-v", filepath.ToSlash(conf)+":/nats.conf:ro", img, "-c", "/nats.conf"); err != nil {
		return err
	}
	if n.nc, err = nats.Connect("nats://127.0.0.1:"+n.puerto, nats.UserInfo("emisor", "emisor"), nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(-1), nats.ReconnectWait(200*time.Millisecond), nats.ReconnectBufSize(-1)); err != nil {
		return err
	}
	// Conecta en segundo plano y no guarda lo publicado mientras tanto: sin esperar, el router puede llegar antes a NATS y
	// la primera publicación falla.
	for lim := time.Now().Add(20 * time.Second); !n.nc.IsConnected(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(lim) {
			return fmt.Errorf("el emisor no conectó a NATS: %w", n.nc.LastError())
		}
	}
	n.r, err = n.nuevoRouter("suscripciones")
	return err
}

func (n *natsPrueba) nuevoRouter(nombre string) (*router, error) {
	r := &router{nombre: nombre,
		vars: append(slices.Clone(entornoAbierto), map[string]string{
			"SV_GQL_SUPERGRAFO": "../suscripciones/supergrafo.json", "SV_NATS_URL": "nats://127.0.0.1:" + n.puerto}),
		extra: fmt.Sprintf("version: \"1\"\noverrides: { subgraphs: { ventas: { routing_url: %q } } }\n", urlVentas+"/graphql")}
	if err := r.arrancar(binario, carpeta); err != nil {
		r.parar()
		return nil, fmt.Errorf("router %s: %w\n%s", nombre, err, r.log.String())
	}
	return r, nil
}

func pararNATS() {
	if natsRef == nil {
		return
	}
	if natsRef.r != nil {
		natsRef.r.parar()
	}
	if natsRef.nc != nil {
		natsRef.nc.Close()
	}
	if natsRef.id != "" {
		_, _ = docker("rm", "-f", natsRef.id)
	}
}

func puertoLibre() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer func() { _ = l.Close() }()
	_, p, err := net.SplitHostPort(l.Addr().String())
	return p, err
}

// suscritos devuelve los subjects ui.> con suscriptor en NATS.
func (n *natsPrueba) suscritos() []string {
	res, err := http.Get("http://127.0.0.1:" + n.monitor + "/connz?subs=1")
	if err != nil {
		return nil
	}
	defer func() { _ = res.Body.Close() }()
	var c struct {
		Connections []struct {
			Subs []string `json:"subscriptions_list"`
		}
	}
	_ = json.NewDecoder(res.Body).Decode(&c)
	var out []string
	for _, x := range c.Connections {
		for _, s := range x.Subs {
			if strings.HasPrefix(s, "ui.") {
				out = append(out, s)
			}
		}
	}
	return out
}

// esperarSuscritos: graphql-transport-ws no confirma la suscripción.
func (n *natsPrueba) esperarSuscritos(t *testing.T, total int) {
	t.Helper()
	esperar(t, fmt.Sprintf("%d suscripciones en NATS", total), func() bool { return len(n.suscritos()) == total })
}

func esperar(t *testing.T, que string, listo func() bool) {
	t.Helper()
	for lim := time.Now().Add(20 * time.Second); !listo(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(lim) {
			t.Fatalf("no llegó a tiempo: %s", que)
		}
	}
}

// publicar hace lo que el relay con EspejoUI (libs-go/eventos).
func (n *natsPrueba) publicar(t *testing.T, tenant, venta, id string) {
	t.Helper()
	if err := n.nc.Publish("ui."+tenant+".ventas.resultado."+venta, fmt.Appendf(nil, `{"__typename":"ResultadoVenta","id":%q}`, id)); err != nil {
		t.Fatal(err)
	}
}

// ---------- subgrafo ventas ----------

// responderVentas resuelve la entidad con el tenant del token que le manda el router.
func responderVentas(w http.ResponseWriter, r *http.Request, cuerpo []byte) {
	var q struct {
		Variables struct{ Representations []struct{ ID string } }
	}
	_ = json.Unmarshal(cuerpo, &q)
	if q.Variables.Representations == nil {
		_, _ = io.WriteString(w, `{"data":{"horaVentas":"2026-12-28T10:00:00-05:00"}}`)
		return
	}
	var claims struct{ Tenant map[string]any }
	if partes := strings.Split(r.Header.Get("Authorization"), "."); len(partes) == 3 {
		b, _ := base64.RawURLEncoding.DecodeString(partes[1])
		_ = json.Unmarshal(b, &claims)
	}
	visto := ""
	for id := range claims.Tenant {
		visto = id
	}
	var ents []map[string]any
	for _, e := range q.Variables.Representations {
		ents = append(ents, map[string]any{"__typename": "ResultadoVenta", "id": e.ID, "estado": "CONFIRMADA", "tenantVisto": visto})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"_entities": ents}})
}

// ---------- cliente ----------

type clienteWS struct {
	t *testing.T
	c *websocket.Conn
}

func (r *router) abrir(t *testing.T, tok string) clienteWS {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, res, err := websocket.Dial(ctx, "ws://"+r.dir+"/graphql", &websocket.DialOptions{Subprotocols: []string{"graphql-transport-ws"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Body != nil {
		_ = res.Body.Close()
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	w := clienteWS{t, c}
	w.escribir(msgWS{Type: "connection_init", Payload: fmt.Appendf(nil, `{"Authorization":"Bearer %s"}`, tok)})
	if m, err := w.leer(5 * time.Second); err != nil || m.Type != "connection_ack" {
		t.Fatalf("connection_init: %+v, %v", m, err)
	}
	return w
}

func (w clienteWS) escribir(m msgWS) {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(w.t.Context(), 5*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, w.c, m); err != nil {
		w.t.Fatal(err)
	}
}

func (w clienteWS) suscribir(id, venta string) {
	w.t.Helper()
	p, _ := json.Marshal(map[string]any{"query": `subscription S($v: ID!) { ventaResultado(ventaId: $v) { id estado tenantVisto } }`,
		"variables": map[string]any{"v": venta}})
	w.escribir(msgWS{ID: id, Type: "subscribe", Payload: p})
}

// leer: si vence el plazo, coder/websocket cierra la conexión.
func (w clienteWS) leer(plazo time.Duration) (msgWS, error) {
	ctx, cancel := context.WithTimeout(w.t.Context(), plazo)
	defer cancel()
	var m msgWS
	err := wsjson.Read(ctx, w.c, &m)
	return m, err
}

type resultado struct{ ID, Estado, TenantVisto string }

func resultadoDe(m msgWS) (resultado, bool) {
	var p struct {
		Data struct{ VentaResultado *resultado }
	}
	if m.Type != "next" || json.Unmarshal(m.Payload, &p) != nil || p.Data.VentaResultado == nil {
		return resultado{}, false
	}
	return *p.Data.VentaResultado, true
}

func (w clienteWS) recibir(id, tenant string) {
	w.t.Helper()
	m, err := w.leer(5 * time.Second)
	if got, ok := resultadoDe(m); !ok || got != (resultado{id, "CONFIRMADA", tenant}) {
		w.t.Fatalf("%s %s, %v; se esperaba %s de %s", m.Type, m.Payload, err, id, tenant)
	}
}

func deTenant(t *testing.T, tenant string) string {
	return token(t, func(c jwt.MapClaims) { c["tenant"] = map[string]any{tenant: map[string]any{}} })
}

func queVence(t *testing.T, en time.Duration) (string, time.Time) {
	exp := time.Now().Add(en).Truncate(time.Second)
	return token(t, func(c jwt.MapClaims) { c["exp"] = exp.Unix() }), exp
}

// ---------- pruebas ----------

// Los dos tenants piden la misma venta: cada uno recibe solo lo suyo, y el subgrafo dueño ve
// el token de cada suscriptor.
func TestSuscripcionAislada(t *testing.T) {
	n := conNATS(t)
	a, b := n.r.abrir(t, deTenant(t, tenantA)), n.r.abrir(t, deTenant(t, tenantB))
	a.suscribir("1", "v1")
	b.suscribir("1", "v1")
	n.esperarSuscritos(t, 2)
	n.publicar(t, "_tenant_", "v1", "plantilla")
	n.publicar(t, tenantA, "v2", "otra venta")
	n.publicar(t, tenantA, "v1", "de A")
	n.publicar(t, tenantB, "v1", "de B")
	a.recibir("de A", tenantA)
	b.recibir("de B", tenantB)
	for nombre, w := range map[string]clienteWS{"A": a, "B": b} {
		if m, err := w.leer(300 * time.Millisecond); err == nil {
			t.Errorf("%s recibió de más: %s", nombre, m.Payload)
		}
	}
	n.esperarSuscritos(t, 0)
}

func TestSuscripcionRechazada(t *testing.T) {
	n := conNATS(t)
	for nombre, c := range map[string]struct{ tok, venta string }{
		"token sin tenant": {token(t, func(c jwt.MapClaims) { delete(c, "tenant") }), "v1"},
		"comodín *":        {deTenant(t, tenantA), "*"},
		"comodín >":        {deTenant(t, tenantA), ">"},
		"argumento vacío":  {deTenant(t, tenantA), ""},
	} {
		t.Run(nombre, func(t *testing.T) {
			w := n.r.abrir(t, c.tok)
			w.suscribir("1", c.venta)
			m, err := w.leer(5 * time.Second)
			if _, ok := resultadoDe(m); err != nil || ok || !strings.Contains(string(m.Payload), "message") {
				t.Fatalf("%s %s, %v; se esperaba un error", m.Type, m.Payload, err)
			}
			if s := n.suscritos(); len(s) > 0 {
				t.Errorf("quedó suscrito a %v", s)
			}
		})
	}
}

// GQL-NF3: 2 tenants × 100 suscriptores, 1 000 eventos, 0 entregas cruzadas. GQL-NF4: p95 < 200 ms
// desde NATS hasta el cliente, con la entidad resuelta por el subgrafo. Cada suscriptor tiene un
// gemelo en el otro tenant con la misma consulta y la misma venta.
func TestSuscripcionCarga(t *testing.T) {
	n := conNATS(t)
	const conexiones, porConexion, eventos = 10, 10, 1000
	var (
		mu         sync.Mutex
		enviados   = map[string]time.Time{}
		recibidos  = map[string]int{}
		latencias  []time.Duration
		incorrecto []string
	)
	for _, tenant := range []string{tenantA, tenantB} {
		tok := deTenant(t, tenant)
		for c := range conexiones {
			w := n.r.abrir(t, tok)
			for s := range porConexion {
				w.suscribir(strconv.Itoa(s), fmt.Sprintf("carga-%d", c*porConexion+s))
			}
			go func() {
				for {
					var m msgWS
					if wsjson.Read(t.Context(), w.c, &m) != nil {
						return
					}
					ahora := time.Now()
					got, ok := resultadoDe(m)
					mu.Lock()
					if !ok || got.TenantVisto != tenant || !strings.HasPrefix(got.ID, tenant) {
						incorrecto = append(incorrecto, tenant+" recibió "+string(m.Payload))
					} else {
						recibidos[got.ID]++
						latencias = append(latencias, ahora.Sub(enviados[got.ID]))
					}
					mu.Unlock()
				}
			}()
		}
	}
	n.esperarSuscritos(t, 2*conexiones*porConexion)
	for i := range eventos {
		tenant := []string{tenantA, tenantB}[i%2]
		id := fmt.Sprintf("%s|%d", tenant, i)
		mu.Lock()
		enviados[id] = time.Now()
		mu.Unlock()
		n.publicar(t, tenant, fmt.Sprintf("carga-%d", (i/2)%(conexiones*porConexion)), id)
		time.Sleep(2 * time.Millisecond)
	}
	total := func() int { mu.Lock(); defer mu.Unlock(); return len(latencias) + len(incorrecto) }
	esperar(t, "todos los eventos", func() bool { return total() >= eventos })
	time.Sleep(300 * time.Millisecond) // por si llegara alguno de más
	mu.Lock()
	defer mu.Unlock()
	if len(incorrecto) > 0 || len(recibidos) != eventos || len(latencias) != eventos {
		t.Fatalf("GQL-NF3: %d eventos distintos en %d entregas; incorrectas: %v", len(recibidos), len(latencias), incorrecto)
	}
	slices.Sort(latencias)
	p95 := latencias[eventos*95/100]
	t.Logf("GQL-NF3: %d eventos, 0 cruzados. GQL-NF4: p50 %v, p95 %v, máx. %v", eventos, latencias[eventos/2], p95, latencias[eventos-1])
	if p95 >= 200*time.Millisecond {
		t.Errorf("GQL-NF4: p95 %v", p95)
	}
}

// P-GQL-12: varias notificaciones seguidas al mismo subject llegan todas y en orden. Cosmo las
// perdía; lo corrige el fork (go.mod, docs/cosmo.md §8).
func TestSuscripcionRafaga(t *testing.T) {
	n := conNATS(t)
	w := n.r.abrir(t, deTenant(t, tenantA))
	w.suscribir("1", "rafaga")
	n.esperarSuscritos(t, 1)
	const total = 100
	for i := range total {
		n.publicar(t, tenantA, "rafaga", strconv.Itoa(i))
	}
	for i := range total {
		w.recibir(strconv.Itoa(i), tenantA)
	}
}

// R537: la conexión se cierra en exp aunque no haya eventos ni consultas. Sin Docker, para
// que corra también en `task test:race` (Linux: Cosmo lee con epoll).
func TestWebSocketVencido(t *testing.T) {
	tok, exp := queVence(t, 3*time.Second)
	quieta, conConsulta := local.abrir(t, tok), local.abrir(t, tok)
	conConsulta.escribir(msgWS{ID: "1", Type: "subscribe", Payload: fmt.Appendf(nil, `{"query":%q}`, qHora)})
	for _, tipo := range []string{"next", "complete"} {
		if m, err := conConsulta.leer(5 * time.Second); err != nil || m.Type != tipo {
			t.Fatalf("antes de exp: %+v, %v", m, err)
		}
	}
	quieta.vencer(exp)
	conConsulta.vencer(exp)
}

// vencer exige el cierre 4403 en exp.
func (w clienteWS) vencer(exp time.Time) {
	w.t.Helper()
	m, err := w.leer(10 * time.Second)
	if d := time.Since(exp); websocket.CloseStatus(err) != cierreVencido || d < -50*time.Millisecond || d > time.Second {
		w.t.Errorf("%+v, %v, %v después de exp; se esperaba el cierre %d", m, err, d, cierreVencido)
	}
}

// Al vencer se liberan las suscripciones en NATS. Renovar es reconectar.
func TestSuscripcionVencida(t *testing.T) {
	n := conNATS(t)
	tok, exp := queVence(t, 3*time.Second)
	w := n.r.abrir(t, tok)
	w.suscribir("1", "v1")
	n.esperarSuscritos(t, 1)
	n.publicar(t, tenantA, "v1", "antes")
	w.recibir("antes", tenantA)
	w.vencer(exp)
	n.esperarSuscritos(t, 0)

	otra := n.r.abrir(t, deTenant(t, tenantA))
	otra.suscribir("1", "v1")
	n.esperarSuscritos(t, 1)
	n.publicar(t, tenantA, "v1", "renovada")
	otra.recibir("renovada", tenantA)
}

// Con NATS caído el router arranca y responde consultas. Al volver, las suscripciones abiertas
// siguen sin que el cliente haga nada.
func TestSuscripcionNATSCaido(t *testing.T) {
	n := conNATS(t)
	w := n.r.abrir(t, deTenant(t, tenantA))
	w.suscribir("1", "v1")
	n.esperarSuscritos(t, 1)
	if _, err := docker("kill", n.id); err != nil {
		t.Fatal(err)
	}
	esperar(t, "NATS caído", func() bool { return !n.nc.IsConnected() })
	nuevo, err := n.nuevoRouter("sin-nats")
	if err != nil {
		t.Fatal(err)
	}
	defer nuevo.parar()
	for _, r := range []*router{n.r, nuevo} {
		if res := r.consultar(t, token(t, nil), "{ horaVentas }"); res.Estado != http.StatusOK || len(res.Errors) > 0 {
			t.Errorf("%s sin NATS: %d %s", r.nombre, res.Estado, res.Cuerpo)
		}
	}
	if err := n.nc.Publish("ui.x", nil); !errors.Is(err, nats.ErrReconnectBufExceeded) {
		t.Errorf("publicar sin NATS: %v", err)
	}

	if _, err := docker("start", n.id); err != nil {
		t.Fatal(err)
	}
	esperar(t, "reconexión", func() bool { return n.nc.IsConnected() && len(n.suscritos()) == 1 })
	esperar(t, "reconexión del router nuevo", func() bool { return strings.Contains(nuevo.log.String(), "NATS connection established") })
	otra := nuevo.abrir(t, deTenant(t, tenantA))
	otra.suscribir("1", "v2")
	n.esperarSuscritos(t, 2)
	n.publicar(t, tenantA, "v1", "tras la caída")
	n.publicar(t, tenantA, "v2", "router nuevo")
	w.recibir("tras la caída", tenantA)
	otra.recibir("router nuevo", tenantA)
}
