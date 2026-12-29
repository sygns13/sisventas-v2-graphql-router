// Package integracion prueba el binario del router con config/config.yaml y el
// supergrafo fijado, contra subgrafos e IdP falsos (13-graphql-lectura T3). Sin red
// externa; solo las suscripciones usan Docker, para NATS (T4).
package integracion

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	issuer  = "https://auth.prueba/realms/sisventas"
	tenantA = "01938f00-0000-7000-8000-00000000e00a"
	tenantB = "01938f00-0000-7000-8000-00000000e00b"
	// Única operación persistida en la prueba de producción.
	opPersistida = "query Prueba_Hora { horaServidor }"
)

var (
	claveKC, claveAjena *rsa.PrivateKey
	local, prod, corto  *router
	subgrafos           *falsos
	// Para levantar más routers desde una prueba.
	binario, carpeta string
	entornoAbierto   []map[string]string
	urlVentas        string
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "graphql-router")
	if err != nil {
		log.Fatal(err)
	}
	codigo, err := correr(m, dir)
	_ = os.RemoveAll(dir)
	if err != nil {
		log.Fatal(err)
	}
	os.Exit(codigo)
}

func correr(m *testing.M, dir string) (int, error) {
	bin := filepath.Join(dir, "graphql-router")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/graphql-router").CombinedOutput(); err != nil {
		return 0, fmt.Errorf("compilar: %w\n%s", err, out)
	}
	var err error
	if claveKC, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
		return 0, err
	}
	if claveAjena, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
		return 0, err
	}
	idp := httptest.NewServer(http.HandlerFunc(servirJWKS))
	defer idp.Close()
	subgrafos = &falsos{ultima: map[string]http.Header{}}
	overrides := "version: \"1\"\noverrides:\n  subgraphs:\n"
	for _, s := range []string{"organizacion", "catalogo", "clientes", "precios"} {
		srv := httptest.NewServer(subgrafos.de(s))
		defer srv.Close()
		overrides += fmt.Sprintf("    %s: { routing_url: %q }\n", s, srv.URL+"/graphql")
	}

	ops := filepath.Join(dir, "ops", "operaciones")
	if err := os.MkdirAll(ops, 0o700); err != nil {
		return 0, err
	}
	cuerpo, _ := json.Marshal(map[string]any{"version": 1, "body": opPersistida})
	if err := os.WriteFile(filepath.Join(ops, sha(opPersistida)+".json"), cuerpo, 0o600); err != nil {
		return 0, err
	}
	base := map[string]string{
		"SV_IDP_ISSUER": issuer, "SV_IDP_JWKS_URL": idp.URL + "/certs",
		"SV_GQL_SUPERGRAFO": "../../grafo/supergrafo.json", "SV_GQL_OPERACIONES": filepath.ToSlash(filepath.Dir(ops)),
		"SV_OTEL_HABILITADO": "false", "SV_NATS_URL": "nats://127.0.0.1:1", "SV_NATS_PASSWORD": "prueba",
	}
	abierto := map[string]string{"SV_ENV": "local", "SV_GQL_INTROSPECCION": "true", "SV_GQL_SOLO_PERSISTIDAS": "false"}
	// Un collector que no responde: el router no depende de él.
	conTrazas := map[string]string{"SV_OTEL_HABILITADO": "true", "SV_OTEL_ENDPOINT": "http://127.0.0.1:1"}

	local = &router{nombre: "local", vars: []map[string]string{base, abierto, conTrazas}, extra: overrides}
	prod = &router{nombre: "prod", vars: []map[string]string{base}, extra: overrides}
	// timeout_global menor que el de los subgrafos (2 s), para verlo cortar; organizacion, caído.
	corto = &router{nombre: "corto", vars: []map[string]string{base, abierto}, extra: strings.Replace(overrides,
		"organizacion: {", "organizacion: { routing_url: \"http://127.0.0.1:1/graphql\" } #", 1) +
		"modules: { svtenant: { timeout_global: 1s, max_mensaje_ws: 65536, max_alias: 30 } }\n"}

	ventas := httptest.NewServer(subgrafos.de("ventas"))
	defer ventas.Close()
	binario, carpeta, entornoAbierto, urlVentas = bin, dir, []map[string]string{base, abierto}, ventas.URL
	defer pararNATS()

	routers := []*router{local, prod, corto}
	errs := make([]error, len(routers))
	var wg sync.WaitGroup
	for i, r := range routers {
		wg.Go(func() { errs[i] = r.arrancar(bin, dir) })
	}
	wg.Wait()
	defer func() {
		for _, r := range routers {
			r.parar()
		}
	}()
	for i, err := range errs {
		if err != nil {
			return 0, fmt.Errorf("router %s: %w\n%s", routers[i].nombre, err, routers[i].log.String())
		}
	}
	return m.Run(), nil
}

// ---------- router ----------

type router struct {
	nombre string
	vars   []map[string]string
	extra  string
	dir    string // 127.0.0.1:<puerto>
	cmd    *exec.Cmd
	fin    chan struct{} // se cierra cuando el proceso termina
	log    bufer
}

// bufer: el proceso escribe mientras la prueba lee.
type bufer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *bufer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *bufer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func (r *router) arrancar(bin, dir string) error {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	r.dir = l.Addr().String()
	_ = l.Close()
	extra := filepath.Join(dir, r.nombre+".yaml")
	if err := os.WriteFile(extra, []byte(r.extra), 0o600); err != nil {
		return err
	}
	r.cmd = exec.Command(bin)
	r.cmd.Env = entornoLimpio()
	for _, m := range append(r.vars, map[string]string{"SV_HTTP_ADDR": r.dir, "CONFIG_PATH": "../../config/config.yaml," + extra}) {
		for k, v := range m {
			r.cmd.Env = append(r.cmd.Env, k+"="+v)
		}
	}
	r.cmd.Stdout, r.cmd.Stderr = &r.log, &r.log
	if err := r.cmd.Start(); err != nil {
		return err
	}
	r.fin = make(chan struct{})
	go func() { _ = r.cmd.Wait(); close(r.fin) }()
	for lim := time.Now().Add(30 * time.Second); time.Now().Before(lim); {
		select {
		case <-r.fin:
			return errors.New("terminó al arrancar")
		case <-time.After(100 * time.Millisecond):
		}
		res, err := http.Get("http://" + r.dir + "/health/ready")
		if err != nil {
			continue
		}
		_ = res.Body.Close()
		if res.StatusCode == http.StatusOK {
			return nil
		}
	}
	return fmt.Errorf("no quedó listo en 30 s")
}

func (r *router) parar() {
	if r.fin != nil {
		_ = r.cmd.Process.Kill()
		<-r.fin
	}
}

// entornoLimpio: sin las variables SV_* de quien corre las pruebas (task las carga de plataforma/.env).
func entornoLimpio() []string {
	var out []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "SV_") && !strings.HasPrefix(kv, "CONFIG_PATH=") {
			out = append(out, kv)
		}
	}
	return out
}

// ---------- IdP ----------

func servirJWKS(w http.ResponseWriter, _ *http.Request) {
	b64 := base64.RawURLEncoding.EncodeToString
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
		"kty": "RSA", "kid": "kc-1", "alg": "RS256", "use": "sig",
		"n": b64(claveKC.N.Bytes()), "e": b64(big.NewInt(int64(claveKC.E)).Bytes()),
	}}})
}

// token como los de Keycloak; cambiar modifica los claims.
func token(t testing.TB, cambiar func(jwt.MapClaims)) string {
	t.Helper()
	return firmar(t, jwt.SigningMethodRS256, claveKC, cambiar)
}

func firmar(t testing.TB, alg jwt.SigningMethod, clave any, cambiar func(jwt.MapClaims)) string {
	t.Helper()
	ahora := time.Now()
	c := jwt.MapClaims{
		"iss": issuer, "aud": "sisventas-api", "sub": "u-1", "typ": "Bearer",
		"iat": ahora.Unix(), "exp": ahora.Add(5 * time.Minute).Unix(),
		"tenant": map[string]any{tenantA: map[string]any{}},
	}
	if cambiar != nil {
		cambiar(c)
	}
	tok := jwt.NewWithClaims(alg, c)
	tok.Header["kid"] = "kc-1"
	s, err := tok.SignedString(clave)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// ---------- subgrafos ----------

type falsos struct {
	mu        sync.Mutex
	ultima    map[string]http.Header
	recibidas int
}

func (f *falsos) de(nombre string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.ultima[nombre] = r.Header.Clone()
		f.recibidas++
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		tiene := func(s string) bool { return strings.Contains(string(q), s) }
		switch {
		case nombre == "ventas":
			responderVentas(w, r, q)
		case tiene("horaServidor"):
			_, _ = io.WriteString(w, `{"data":{"horaServidor":"2026-12-28T10:00:00-05:00"}}`)
		case tiene("clientesVarios"): // error interno con todo lo que no debe salir en extensions
			_, _ = io.WriteString(w, `{"data":null,"errors":[{"message":"error interno","path":["clientesVarios"],`+
				`"extensions":{"code":"ERROR_INTERNO","sql":"select * from secreta","stacktrace":["main.go:1"]}}]}`)
		case tiene("cliente"):
			_, _ = io.WriteString(w, `{"data":{"cliente":null},"errors":[{"message":"sin permiso","path":["cliente"],"extensions":{"code":"SIN_PERMISO"}}]}`)
		case tiene("tasasImpuesto"): // JSON que no es GraphQL
			_, _ = io.WriteString(w, `{"detalle":"hunter2"}`)
		case tiene("politicaDescuento"):
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `panic: password=hunter2`)
		case tiene("productoPorCodigoBarras"):
			select {
			case <-r.Context().Done():
			case <-time.After(8 * time.Second):
			}
		case tiene("producto"):
			_, _ = io.WriteString(w, `{"data":{"producto":null}}`)
		default:
			http.Error(w, "consulta no prevista: "+string(q), http.StatusBadRequest)
		}
	}
}

func (f *falsos) cabeceras(nombre string) http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ultima[nombre]
}

func (f *falsos) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.recibidas
}

// ---------- cliente ----------

type respuesta struct {
	Estado int
	Cuerpo string
	Dur    time.Duration
	Data   map[string]any `json:"data"`
	Errors []struct {
		Message    string         `json:"message"`
		Extensions map[string]any `json:"extensions"`
	} `json:"errors"`
}

func (r respuesta) codigos() string {
	var out []string
	for _, e := range r.Errors {
		out = append(out, fmt.Sprint(e.Extensions["code"]))
	}
	return strings.Join(out, ",")
}

func (r *router) enviar(t testing.TB, tok string, cuerpo []byte, cab map[string]string) respuesta {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+r.dir+"/graphql", bytes.NewReader(cuerpo))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for k, v := range cab {
		req.Header.Set(k, v)
	}
	ini := time.Now()
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	out := respuesta{Estado: res.StatusCode, Cuerpo: string(b), Dur: time.Since(ini)}
	_ = json.Unmarshal(b, &out)
	return out
}

func (r *router) consultar(t testing.TB, tok, q string) respuesta {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"query": q})
	return r.enviar(t, tok, b, nil)
}

func sha(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}
