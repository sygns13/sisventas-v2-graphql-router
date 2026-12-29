package svtenant

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/gobwas/ws"
	"github.com/gobwas/ws/wsutil"
	"github.com/golang-jwt/jwt/v5"
)

func initCon(t *testing.T, claims jwt.MapClaims) []byte {
	t.Helper()
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("da igual: la firma la revisa Cosmo"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"type": "connection_init", "payload": map[string]any{"Authorization": "Bearer " + tok}})
	return b
}

func TestPrimerTexto(t *testing.T) {
	parte := func(op ws.OpCode, fin bool, s string) ws.Frame { return ws.NewFrame(op, fin, []byte(s)) }
	for nombre, datos := range map[string][]byte{
		"una trama":           tramas(parte(ws.OpText, true, "hola mundo"), parte(ws.OpText, true, "otro")),
		"fragmentos y ping":   tramas(parte(ws.OpText, false, "hola"), ws.NewPingFrame([]byte("ping")), parte(ws.OpContinuation, true, " mundo")),
		"antes, un binario":   tramas(parte(ws.OpBinary, true, "xx"), parte(ws.OpText, true, "hola mundo")),
		"antes, un ping":      tramas(ws.NewPingFrame(nil), parte(ws.OpText, true, "hola mundo")),
		"binario fragmentado": tramas(parte(ws.OpBinary, false, "x"), parte(ws.OpContinuation, true, "x"), parte(ws.OpText, true, "hola mundo")),
	} {
		for _, paso := range []int{1, 3} { // como lee Cosmo: por partes
			ct := contadorTramas{max: 1000, copiar: true}
			var got []string
			for i := 0; i < len(datos); i += paso {
				if err := ct.avanzar(datos[i:min(i+paso, len(datos))]); err != nil {
					t.Fatal(err)
				}
				if b := ct.primerTexto(); b != nil {
					got = append(got, string(b))
				}
			}
			if len(got) != 1 || got[0] != "hola mundo" {
				t.Errorf("%s (de a %d): %q", nombre, paso, got)
			}
		}
	}
}

func TestExpiracion(t *testing.T) {
	exp := time.Now().Add(time.Minute).Truncate(time.Second)
	if got, ok := expiracion(initCon(t, jwt.MapClaims{"exp": exp.Unix()})); !ok || !got.Equal(exp) {
		t.Errorf("exp = %v, %v; se esperaba %v", got, ok, exp)
	}
	for nombre, init := range map[string][]byte{
		"sin exp": initCon(t, jwt.MapClaims{}), "sin payload": []byte(`{"type":"connection_init"}`), "no es JSON": []byte("x"),
		"token vacío": []byte(`{"payload":{"Authorization":""}}`), "no es JWT": []byte(`{"payload":{"Authorization":"Bearer a.b.c"}}`),
		"no es texto": []byte(`{"payload":{"Authorization":7}}`),
	} {
		if got, ok := expiracion(init); ok {
			t.Errorf("%s: %v", nombre, got)
		}
	}
}

// parTCP devuelve el lado del servidor, envuelto, y el del cliente.
func parTCP(t *testing.T) (*conexionWS, net.Conn) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	cliente, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	servidor, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	c := nuevaConexionWS(servidor, 1<<16)
	t.Cleanup(func() { _ = cliente.Close(); _ = c.Close() })
	_ = cliente.SetDeadline(time.Now().Add(10 * time.Second))
	return c, cliente
}

// En exp, sin actividad, el cliente recibe 4403 y la lectura de Cosmo falla. La trama de
// cierre que Cosmo manda después no llega.
func TestCierreAlVencer(t *testing.T) {
	c, cliente := parTCP(t)
	if err := wsutil.WriteClientText(cliente, initCon(t, jwt.MapClaims{"exp": time.Now().Unix() + 1})); err != nil {
		t.Fatal(err)
	}
	leido := make(chan error, 1)
	go func() {
		_, err := wsutil.ReadClientText(c)
		if err == nil {
			_, err = wsutil.ReadClientText(c) // queda esperando, sin plazo
		}
		_ = ws.WriteFrame(c, ws.NewCloseFrame(ws.NewCloseFrameBody(ws.StatusNormalClosure, "")))
		_ = c.Close()
		leido <- err
	}()
	_, err := wsutil.ReadServerText(cliente)
	var cierre wsutil.ClosedError
	if !errors.As(err, &cierre) || cierre.Code != codigoVencido {
		t.Fatalf("el cliente recibió %v, se esperaba el cierre %d", err, codigoVencido)
	}
	if err := <-leido; !errors.Is(err, errTokenVencido) {
		t.Errorf("la lectura de Cosmo terminó con %v", err)
	}
	if b, _ := io.ReadAll(cliente); len(b) > 0 {
		t.Errorf("llegó algo después del cierre: %x", b)
	}
}

// Cosmo escribe cada trama en dos partes: el cierre espera a que termine.
func TestCierreNoParteUnaTrama(t *testing.T) {
	c, cliente := parTCP(t)
	f := ws.NewTextFrame([]byte("completo"))
	if err := ws.WriteHeader(c, f.Header); err != nil {
		t.Fatal(err)
	}
	c.vencer()
	if _, err := c.Write(f.Payload); err != nil {
		t.Fatal(err)
	}
	if err := wsutil.WriteServerText(c, []byte("tarde")); err != nil {
		t.Fatal(err)
	}
	if b, err := wsutil.ReadServerText(cliente); err != nil || string(b) != "completo" {
		t.Fatalf("%q, %v", b, err)
	}
	var cierre wsutil.ClosedError
	if b, err := wsutil.ReadServerText(cliente); !errors.As(err, &cierre) || cierre.Code != codigoVencido {
		t.Fatalf("%q, %v; se esperaba el cierre", b, err)
	}
}
