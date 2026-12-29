//go:build e2e

// Pruebas de punta a punta de graphql-router contra el stack local (13-graphql-lectura
// T3): Traefik, tokens reales de Keycloak y los subgrafos reales.
//
// Requiere `task up:graphql-router` en ../plataforma y la semilla de usuarios (en
// ../identidad: `task k6 -- semilla.js`). `task e2e` carga ../plataforma/.env.
package e2e_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sygns13/sisventas-v2-libs-go/auth/testkit/kc"
)

type obj = map[string]any

func env(t *testing.T, k, def string) string {
	t.Helper()
	if v := os.Getenv(k); v != "" {
		return v
	}
	if def == "" {
		t.Fatalf("falta la variable %s: correr con task e2e", k)
	}
	return def
}

func dominio(t *testing.T) string { return env(t, "SV_DOMINIO", "sisventas.localhost") }

// clienteHTTP resuelve *.<dominio> a 127.0.0.1 (Windows no resuelve *.localhost
// fuera del navegador).
func clienteHTTP(t *testing.T) *http.Client {
	destino := net.JoinHostPort("127.0.0.1", env(t, "SV_HTTPS_PORT", "443"))
	d := &net.Dialer{Timeout: 5 * time.Second}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, red, _ string) (net.Conn, error) { return d.DialContext(ctx, red, destino) }
	return &http.Client{Transport: tr, Timeout: 20 * time.Second}
}

// sesion llama por Traefik con el token de un usuario.
type sesion struct {
	base string // https://app.<dominio>
	c    *http.Client
	tok  string
}

func (s sesion) enviar(t *testing.T, metodo, ruta string, cab map[string]string, cuerpo any) (int, []byte) {
	t.Helper()
	b, err := json.Marshal(cuerpo)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), metodo, s.base+ruta, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", uuid.NewString())
	if s.tok != "" {
		req.Header.Set("Authorization", "Bearer "+s.tok)
	}
	for k, v := range cab {
		req.Header.Set(k, v)
	}
	res, err := s.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	r, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, r
}

// consultaGET manda una consulta en la URL por HTTP/1.1 (HTTP/2 no tiene Upgrade) y devuelve el estado.
func (s sesion) consultaGET(t *testing.T, ruta string, cab map[string]string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.base+ruta+"?query="+url.QueryEscape("{ horaServidor }"), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.tok)
	for k, v := range cab {
		req.Header.Set(k, v)
	}
	tr := s.c.Transport.(*http.Transport).Clone()
	tr.ForceAttemptHTTP2, tr.TLSClientConfig = false, &tls.Config{NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12}
	tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	defer tr.CloseIdleConnections()
	res, err := (&http.Client{Transport: tr, Timeout: s.c.Timeout}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

// api llama a un comando REST y exige el estado.
func (s sesion) api(t *testing.T, metodo, ruta string, cuerpo any, estado int, v any) {
	t.Helper()
	e, r := s.enviar(t, metodo, "/api"+ruta, nil, cuerpo)
	if e != estado {
		t.Fatalf("%s %s = %d %s, se esperaba %d", metodo, ruta, e, r, estado)
	}
	if v != nil {
		if err := json.Unmarshal(r, v); err != nil {
			t.Fatalf("%s %s: %v: %s", metodo, ruta, err, r)
		}
	}
}

func (s sesion) crear(t *testing.T, ruta string, cuerpo any) string {
	t.Helper()
	var m struct{ ID string }
	s.api(t, http.MethodPost, ruta, cuerpo, http.StatusCreated, &m)
	return m.ID
}

// leer hace una consulta GraphQL que debe salir sin errores.
func (s sesion) leer(t *testing.T, q string, vars obj, v any) {
	t.Helper()
	e, r := s.enviar(t, http.MethodPost, "/graphql", nil, obj{"query": q, "variables": vars})
	var g struct {
		Data   json.RawMessage
		Errors json.RawMessage
	}
	if err := json.Unmarshal(r, &g); err != nil || e != http.StatusOK || g.Errors != nil {
		t.Fatalf("GraphQL = %d %s", e, r)
	}
	if err := json.Unmarshal(g.Data, v); err != nil {
		t.Fatal(err)
	}
}

// ---------- bases de la empresa B (igual que la e2e de precios-promociones) ----------

func conectar(t *testing.T, svc, rol string) *pgx.Conn {
	t.Helper()
	u := url.URL{
		Scheme: "postgres",
		User: url.UserPassword(svc+"_"+rol,
			env(t, "SV_PG_"+strings.ToUpper(svc)+"_"+strings.ToUpper(rol)+"_PASSWORD", "")),
		Host:     net.JoinHostPort("127.0.0.1", env(t, "SV_PG_PORT", "56432")),
		Path:     svc,
		RawQuery: "sslmode=disable",
	}
	// Sin el contexto de la prueba: la limpieza conecta cuando ya terminó.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 10*time.Second)
	defer cancel()
	c, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatalf("conectar como %s_%s (¿SV_PUBLICAR_PUERTOS=1?): %v", svc, rol, err)
	}
	return c
}

func enB(t *testing.T, svc, rol string, fn func(context.Context, pgx.Tx) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 20*time.Second)
	defer cancel()
	c := conectar(t, svc, rol)
	defer func() { _ = c.Close(ctx) }()
	if err := pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", kc.TenantB.String()); err != nil {
			return err
		}
		return fn(ctx, tx)
	}); err != nil {
		t.Fatalf("base %s: %v", svc, err)
	}
}

func existe(t *testing.T, svc, consulta string, args ...any) (si bool) {
	t.Helper()
	enB(t, svc, "app", func(ctx context.Context, tx pgx.Tx) error { return tx.QueryRow(ctx, consulta, args...).Scan(&si) })
	return si
}

func esperar(t *testing.T, que string, plazo time.Duration, listo func() bool) {
	t.Helper()
	for lim := time.Now().Add(plazo); !listo(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(lim) {
			t.Fatalf("no llegó a tiempo: %s", que)
		}
	}
}

// docker corre un comando de docker; entorno se agrega al del proceso (los secretos
// van con -e NOMBRE, sin el valor en argv).
func docker(t *testing.T, plazo time.Duration, entorno []string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), plazo)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...) //nolint:gosec // G204: comando fijo de la prueba
	cmd.Env = append(append(os.Environ(), "MSYS_NO_PATHCONV=1"), entorno...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		t.Fatalf("docker %s: %v\n%s%s", args[0], err, out.String(), errOut.String())
	}
	return fmt.Sprint(strings.TrimSpace(out.String()))
}
