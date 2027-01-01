//go:build e2e

package e2e_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	authkit "github.com/sygns13/sisventas-v2-libs-go/auth/testkit"
	"github.com/sygns13/sisventas-v2-libs-go/auth/testkit/kc"
	"github.com/sygns13/sisventas-v2-libs-go/datos"
	"github.com/sygns13/sisventas-v2-libs-go/eventos"
	"github.com/sygns13/sisventas-v2-libs-go/tenant"
	"github.com/sygns13/sisventas-v2-libs-go/testkit"
)

// Tipo que ningún servicio consume: el stream es el del compose.
const tipoPrueba = "pe.sisventas.ventas.PruebaSuscripcion.v1"

func urlNATS(t *testing.T) string {
	return "nats://" + net.JoinHostPort("127.0.0.1", env(t, "SV_NATS_PORT", "54222"))
}

// ventaResultado de punta a punta (H-GQL-04): outbox → relay con EspejoUI → NATS del compose con
// sus permisos → router → Traefik → navegador, con tokens de Keycloak. `ventas` (09) aún no existe:
// el productor, su base y su subgrafo son de la prueba, y el supergrafo es ../suscripciones.
func TestE2E_VentaResultado(t *testing.T) {
	c := clienteHTTP(t)
	issuer := "https://auth." + dominio(t) + "/realms/sisventas"
	idp := kc.Nuevo(t, issuer, c)
	base := routerDePrueba(t, supergrafoVentas(t), issuer, "http://keycloak:8080/realms/sisventas/protocol/openid-connect/certs")
	a := sesion{base: base, c: c, tok: idp.Token(t, kc.VendA)}
	b := a
	b.tok = idp.Token(t, kc.AdminB)

	// Los dos piden la misma venta: solo cambia el tenant del token.
	venta := uuid.Must(uuid.NewV7())
	sa, sb := abrirSuscripcion(t, a, venta), abrirSuscripcion(t, b, venta)
	esperar(t, "las suscripciones en NATS", 20*time.Second, func() bool {
		return suscrito(t, kc.TenantA, venta) && suscrito(t, kc.TenantB, venta)
	})

	confirmar := productorVentas(t)
	for _, x := range []struct {
		tid        uuid.UUID
		suyo, otro <-chan string
	}{{kc.TenantA, sa, sb}, {kc.TenantB, sb, sa}} {
		inicio := time.Now()
		confirmar(x.tid, venta)
		select {
		case m := <-x.suyo:
			t.Logf("tenant %s: %v desde el commit hasta el cliente", x.tid, time.Since(inicio))
			if want := fmt.Sprintf(`next{"data":{"ventaResultado":{"id":%q,"estado":"CONFIRMADA","tenantVisto":%q}}}`, venta, x.tid); m != want {
				t.Errorf("recibió %s\nse esperaba %s", m, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("tenant %s no recibió su venta", x.tid)
		}
		select {
		case m := <-x.otro:
			t.Fatalf("la venta de %s llegó al otro tenant: %s", x.tid, m)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// En exp, el navegador recibe el cierre 4403 a través de Traefik, haya o no suscripciones (R537,
// R548). Los tokens de Keycloak duran minutos: aquí los firma un IdP de prueba.
func TestE2E_TokenVencido(t *testing.T) {
	idp := authkit.NuevoIdP(t)
	destino, err := url.Parse(idp.URL())
	if err != nil {
		t.Fatal(err)
	}
	jwks := enElHost(t, httputil.NewSingleHostReverseProxy(destino)) + strings.TrimPrefix(idp.JWKSURL(), idp.URL())
	s := sesion{base: routerDePrueba(t, supergrafoVentas(t), idp.Issuer, jwks), c: clienteHTTP(t)}

	exp := time.Now().Add(4 * time.Second).Truncate(time.Second)
	s.tok = idp.Firmar(idp.Usuario(kc.TenantA, "vendedor").Vence(exp))
	quieta := abrirWS(t, s)
	suscrita := abrirSuscripcion(t, s, uuid.Must(uuid.NewV7()))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, _, err = quieta.Read(ctx)
	if d := time.Since(exp); websocket.CloseStatus(err) != 4403 || d < -500*time.Millisecond || d > 2*time.Second {
		t.Errorf("sin operaciones: %v, %v después de exp; se esperaba el cierre 4403", err, d)
	}
	select {
	case m, abierta := <-suscrita:
		if abierta {
			t.Errorf("con una suscripción: llegó %s", m)
		}
	case <-ctx.Done():
		t.Error("con una suscripción: sigue abierta")
	}
}

// Los permisos de plataforma/nats/nats-server.conf (design §6): solo graphql lee ui.>, y no
// publica nada; cada servicio notifica en su contexto.
func TestE2E_PermisosNATS(t *testing.T) {
	tid := uuid.NewString()
	for _, x := range []struct {
		usuario, accion, subject string
		permitido                bool
	}{
		{"graphql", "leer", "ui." + tid + ".ventas.resultado.x", true},
		{"graphql", "leer", "sv.ventas.>", false},
		{"graphql", "publicar", "ui." + tid + ".ventas.resultado.x", false},
		{"graphql", "publicar", "$JS.API.INFO", false},
		{"ventas", "publicar", "ui." + tid + ".ventas.resultado.x", true},
		{"ventas", "publicar", "ui." + tid + ".facturacion.firmado.x", false},
		{"ventas", "leer", "ui.>", false},
		{"inventario", "publicar", "ui." + tid + ".inventario.stock.x", true},
		{"facturacion", "publicar", "ui." + tid + ".facturacion.estado.x", true},
		{"reportes", "publicar", "ui." + tid + ".reportes.trabajo.x", true},
		{"ping", "publicar", "ui." + tid + ".ping.x.x", false},
		{"catalogo", "leer", "ui." + tid + ".>", false},
	} {
		t.Run(x.usuario+" "+x.accion+" "+x.subject, func(t *testing.T) {
			rechazos := make(chan error, 1)
			nc, err := nats.Connect(urlNATS(t), nats.UserInfo(x.usuario, env(t, "SV_NATS_"+strings.ToUpper(x.usuario)+"_PASSWORD", "")),
				nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
					select {
					case rechazos <- err:
					default:
					}
				}))
			if err != nil {
				t.Fatal(err)
			}
			defer nc.Close()
			if x.accion == "leer" {
				_, err = nc.SubscribeSync(x.subject)
			} else {
				err = nc.Publish(x.subject, nil)
			}
			if err = errors.Join(err, nc.FlushTimeout(5*time.Second)); err != nil {
				t.Fatal(err)
			}
			// El servidor manda el rechazo antes que la respuesta al Flush, pero nats.go lo entrega aparte.
			select {
			case err = <-rechazos:
			case <-time.After(300 * time.Millisecond):
			}
			if x.permitido && err != nil || !x.permitido && !errors.Is(err, nats.ErrPermissionViolation) {
				t.Errorf("permitido = %v, NATS dijo: %v", x.permitido, err)
			}
		})
	}
}

// enElHost sirve h desde la prueba y devuelve su URL vista desde un contenedor.
func enElHost(t *testing.T, h http.Handler) string {
	t.Helper()
	dir := "127.0.0.1:0" // Docker Desktop reenvía host.docker.internal al loopback
	if runtime.GOOS == "linux" {
		dir = "0.0.0.0:0"
	}
	l, err := net.Listen("tcp", dir) //nolint:gosec // G102: en Linux el contenedor entra por la IP del bridge
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewUnstartedServer(h)
	_ = s.Listener.Close()
	s.Listener = l
	s.Start()
	t.Cleanup(s.Close)
	_, puerto, _ := net.SplitHostPort(l.Addr().String())
	return "http://" + net.JoinHostPort("host.docker.internal", puerto)
}

// subgrafoVentas resuelve la entidad con el tenant del token que le manda el router.
func subgrafoVentas(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Variables struct{ Representations []struct{ ID string } }
	}
	_ = json.NewDecoder(r.Body).Decode(&q)
	var claims struct{ Tenant map[string]any }
	if partes := strings.Split(r.Header.Get("Authorization"), "."); len(partes) == 3 {
		b, _ := base64.RawURLEncoding.DecodeString(partes[1])
		_ = json.Unmarshal(b, &claims)
	}
	visto := ""
	for id := range claims.Tenant {
		visto = id
	}
	ents := []obj{}
	for _, e := range q.Variables.Representations {
		ents = append(ents, obj{"__typename": "ResultadoVenta", "id": e.ID, "estado": "CONFIRMADA", "tenantVisto": visto})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(obj{"data": obj{"_entities": ents}})
}

// supergrafoVentas es el de ../suscripciones, con el subgrafo de la prueba.
func supergrafoVentas(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../suscripciones/supergrafo.json")
	if err != nil {
		t.Fatal(err)
	}
	return []byte(strings.ReplaceAll(string(b), "http://ventas:8080", enElHost(t, http.HandlerFunc(subgrafoVentas))))
}

// routerDePrueba levanta otra copia de la imagen, con el supergrafo b, detrás del mismo Traefik. Sirve solo /graphql/ws.
func routerDePrueba(t *testing.T, b []byte, issuer, jwks string) string {
	t.Helper()
	const nombre = "sv-graphql-router-ws-e2e"
	dir := t.TempDir()
	// Legible por el usuario del contenedor (65532).
	if err := errors.Join(os.Chmod(dir, 0o755), //nolint:gosec // G302
		os.WriteFile(filepath.Join(dir, "supergrafo.json"), b, 0o644)); err != nil { //nolint:gosec // G306
		t.Fatal(err)
	}
	host := "suscripciones-e2e." + dominio(t)
	docker(t, 20*time.Second, nil, "rm", "-f", nombre)
	t.Cleanup(func() { docker(t, 20*time.Second, nil, "rm", "-f", nombre) })
	docker(t, 30*time.Second, []string{"SV_NATS_PASSWORD=" + env(t, "SV_NATS_GRAPHQL_PASSWORD", "")}, "run", "-d", "--name", nombre,
		"--network", "sv-edge", "--network", "sv-internal", "--add-host", "host.docker.internal:host-gateway",
		"--read-only", "--cap-drop", "ALL", "--memory", "256m",
		"-l", "com.docker.compose.project=sisventas-v2", // Traefik solo mira este proyecto
		"-l", "traefik.enable=true",
		"-l", "traefik.http.routers.ws-e2e.rule=Host(`"+host+"`) && Path(`/graphql/ws`)",
		"-l", "traefik.http.routers.ws-e2e.entrypoints=websecure",
		"-l", "traefik.http.routers.ws-e2e.middlewares=sv-ratelimit@file,sv-graphql-ws-ruta@file",
		"-l", "traefik.http.services.ws-e2e.loadbalancer.server.port=8080",
		"-e", "SV_ENV=local", "-e", "SV_GQL_SOLO_PERSISTIDAS=false", "-e", "SV_GQL_INTROSPECCION=true",
		"-e", "SV_IDP_ISSUER="+issuer, "-e", "SV_IDP_JWKS_URL="+jwks,
		"-e", "SV_NATS_PASSWORD", "-e", "SV_GQL_SUPERGRAFO=/sup/supergrafo.json", "-v", dir+":/sup:ro",
		"sisventas-v2/graphql-router:local")
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(docker(t, 20*time.Second, nil, "logs", "--tail", "40", nombre))
		}
	})
	s := sesion{base: "https://" + host, c: clienteHTTP(t)}
	esperar(t, "el router con suscripciones, por Traefik", 30*time.Second, func() bool {
		return s.consultaGET(t, "/graphql/ws", nil) == http.StatusMethodNotAllowed // lo responde svtenant
	})
	return s.base
}

// productorVentas hace de `ventas`: su outbox y su relay publican en el NATS del compose.
func productorVentas(t *testing.T) func(tid uuid.UUID, ventas ...uuid.UUID) {
	t.Helper()
	bd := testkit.Postgres(t).BD(t)
	bd.Migrar(t, nil)
	app, poolRelay := testkit.Pool(t, bd.App), testkit.Pool(t, bd.Relay)
	nc, js, err := eventos.Connect("e2e-ventas", eventos.Config{URL: urlNATS(t), Usuario: "ventas", Password: env(t, "SV_NATS_VENTAS_PASSWORD", "")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	fin := make(chan error, 1)
	go func() {
		fin <- eventos.RunRelay(ctx, poolRelay, js, eventos.RelayOpts{EspejoUI: eventos.EspejoUI{
			tipoPrueba: {Tipo: "resultado", ID: "ventaId", Entidad: "ResultadoVenta", Claves: map[string]string{"id": "ventaId"}},
		}})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-fin; err != nil {
			t.Errorf("relay: %v", err)
		}
		// Fuera del stream compartido.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 10*time.Second)
		defer cancel()
		subj, _ := eventos.SubjectNATS(tipoPrueba)
		nombre, err := js.StreamNameBySubject(ctx, subj)
		if err == nil {
			var st jetstream.Stream
			if st, err = js.Stream(ctx, nombre); err == nil {
				err = st.Purge(ctx, jetstream.WithPurgeSubject(subj))
			}
		}
		if err != nil {
			t.Errorf("borrar los eventos de la prueba: %v", err)
		}
	})
	return func(tid uuid.UUID, ventas ...uuid.UUID) {
		t.Helper()
		var evs []eventos.Event
		for _, venta := range ventas {
			e, err := eventos.Nuevo(tipoPrueba, venta, 1, obj{"ventaId": venta})
			if err != nil {
				t.Fatal(err)
			}
			evs = append(evs, e)
		}
		ctx := tenant.With(t.Context(), tid)
		if err := datos.InTenantTx(ctx, app, func(tx pgx.Tx) error { return eventos.EnqueueLote(ctx, tx, evs) }); err != nil {
			t.Fatal(err)
		}
	}
}

// suscrito mira en el monitor de NATS: graphql-transport-ws no confirma la suscripción.
func suscrito(t *testing.T, tid, venta uuid.UUID) bool {
	t.Helper()
	return escucha(t, fmt.Sprintf("ui.%s.ventas.resultado.%s", tid, venta))
}

func escucha(t *testing.T, subject string) bool {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+net.JoinHostPort("127.0.0.1", env(t, "SV_NATS_MON", "58222"))+"/connz?subs=1&limit=1000", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var z struct {
		Connections []struct {
			Subs []string `json:"subscriptions_list"`
		}
	}
	if err := json.NewDecoder(res.Body).Decode(&z); err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(z.Connections, func(c struct {
		Subs []string `json:"subscriptions_list"`
	}) bool {
		return slices.Contains(c.Subs, subject)
	})
}

func abrirWS(t *testing.T, s sesion) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c, res, err := websocket.Dial(ctx, "wss"+strings.TrimPrefix(s.base, "https")+"/graphql/ws",
		&websocket.DialOptions{HTTPClient: &http.Client{Transport: s.c.Transport}, Subprotocols: []string{"graphql-transport-ws"}})
	if err != nil {
		t.Fatalf("abrir /graphql/ws: %v", err)
	}
	if res.Body != nil {
		_ = res.Body.Close()
	}
	t.Cleanup(func() { _ = c.CloseNow() })
	var m struct{ Type string }
	if err := errors.Join(wsjson.Write(ctx, c, obj{"type": "connection_init", "payload": obj{"Authorization": "Bearer " + s.tok}}),
		wsjson.Read(ctx, c, &m)); err != nil || m.Type != "connection_ack" {
		t.Fatalf("connection_init: %s, %v", m.Type, err)
	}
	return c
}

func abrirSuscripcion(t *testing.T, s sesion, venta uuid.UUID) <-chan string {
	t.Helper()
	return suscribir(t, s, `subscription Venta_Resultado($v: ID!) { ventaResultado(ventaId: $v) { id estado tenantVisto } }`, obj{"v": venta})
}

// suscribir entrega cada mensaje que llegue, su tipo y su payload, hasta que se cierre la conexión.
func suscribir(t *testing.T, s sesion, consulta string, vars obj) <-chan string {
	t.Helper()
	return suscribirCon(t, s, obj{"query": consulta, "variables": vars})
}

func suscribirCon(t *testing.T, s sesion, payload obj) <-chan string {
	t.Helper()
	c := abrirWS(t, s)
	if err := wsjson.Write(t.Context(), c, obj{"id": "1", "type": "subscribe", "payload": payload}); err != nil {
		t.Fatal(err)
	}
	ch := make(chan string, 1000)
	go func() {
		defer close(ch)
		var m struct {
			Type    string
			Payload json.RawMessage
		}
		for wsjson.Read(t.Context(), c, &m) == nil {
			ch <- m.Type + string(m.Payload)
		}
	}()
	return ch
}
