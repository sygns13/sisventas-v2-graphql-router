package svtenant

import (
	"bytes"
	"errors"
	"testing"

	"github.com/gobwas/ws"
)

func tramas(fs ...ws.Frame) []byte {
	var b bytes.Buffer
	for _, f := range fs {
		if err := ws.WriteFrame(&b, ws.MaskFrame(f)); err != nil {
			panic(err)
		}
	}
	return b.Bytes()
}

func TestContadorTramas(t *testing.T) {
	const tope = 70_000 // cubre las tres formas de codificar la longitud
	de := func(n int) []byte { return bytes.Repeat([]byte("x"), n) }
	parte := func(op ws.OpCode, fin bool, n int) ws.Frame { return ws.NewFrame(op, fin, de(n)) }
	casos := []struct {
		nombre string
		datos  []byte
		pasa   bool
	}{
		{"corto", tramas(ws.NewTextFrame(de(5))), true},
		{"longitud de 16 bits", tramas(ws.NewTextFrame(de(60_000))), true},
		{"justo en el tope (64 bits)", tramas(ws.NewTextFrame(de(tope))), true},
		{"un byte más", tramas(ws.NewTextFrame(de(tope + 1))), false},
		{"varios mensajes no se suman", tramas(ws.NewTextFrame(de(60_000)), ws.NewTextFrame(de(60_000)), ws.NewTextFrame(nil)), true},
		{"fragmentos dentro del tope", tramas(parte(ws.OpText, false, 30_000), parte(ws.OpContinuation, true, 30_000)), true},
		{"fragmentos que suman más", tramas(parte(ws.OpText, false, 40_000), parte(ws.OpContinuation, true, 40_000)), false},
		{"un ping entre fragmentos no reinicia la cuenta",
			tramas(parte(ws.OpText, false, 40_000), ws.NewPingFrame(de(10)), parte(ws.OpContinuation, true, 40_000)), false},
		{"binario también cuenta", tramas(ws.NewBinaryFrame(de(tope + 1))), false},
		{"longitud declarada enorme, sin contenido", []byte{0x81, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0}, false},
	}
	for _, c := range casos {
		for _, paso := range []int{1, 7, 4096, len(c.datos)} { // cómo llegan cortados los bytes
			ct := contadorTramas{max: tope}
			var err error
			for i := 0; i < len(c.datos) && err == nil; i += paso {
				err = ct.avanzar(c.datos[i:min(i+paso, len(c.datos))])
			}
			if (err == nil) != c.pasa || (err != nil && !errors.Is(err, errMensajeGrande)) {
				t.Errorf("%s (de a %d): err = %v, pasa = %v", c.nombre, paso, err, c.pasa)
			}
			if c.pasa && (ct.saltar != 0 || ct.leidos != 0 || ct.mensaje != 0) {
				t.Errorf("%s (de a %d): quedó a medias: %+v", c.nombre, paso, ct)
			}
		}
	}
}
