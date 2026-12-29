package svtenant

import (
	"bufio"
	"encoding/binary"
	"errors"
	"math"
	"net"
	"net/http"
	"syscall"
)

// Cosmo lee cada mensaje WebSocket entero en memoria, sin tope y antes de validar
// el token de connection_init (io.ReadAll en core/websocket.go, 0.386.0). Además,
// /graphql/ws no pasa por ForwardAuth ni por el límite de 64 KB de Traefik. Por eso
// se cuenta el tamaño declarado en las tramas mientras Cosmo las lee, y la lectura
// falla (Cosmo cierra la conexión) antes de recibir el contenido que se pasa.

var errMensajeGrande = errors.New("mensaje WebSocket demasiado grande")

type escritorWS struct {
	http.ResponseWriter
	max int64
}

// Unwrap permite a http.ResponseController llegar al ResponseWriter original.
func (e *escritorWS) Unwrap() http.ResponseWriter { return e.ResponseWriter }

func (e *escritorWS) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := http.NewResponseController(e.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	return nuevaConexionWS(c, e.max), rw, nil
}

// conexionWS es la conexión que usa Cosmo: limita los mensajes que entran (este archivo) y
// se cierra cuando vence el token (expiracion_ws.go).
type conexionWS struct {
	net.Conn
	entrada contadorTramas
	vida    vida
}

func nuevaConexionWS(c net.Conn, max int64) *conexionWS {
	return &conexionWS{Conn: c, entrada: contadorTramas{max: max, copiar: true},
		vida: vida{salida: contadorTramas{max: math.MaxInt64}}}
}

func (c *conexionWS) Read(p []byte) (int, error) {
	if c.vida.vencida.Load() {
		return 0, errTokenVencido
	}
	n, err := c.Conn.Read(p)
	if c.vida.vencida.Load() {
		return 0, errTokenVencido
	}
	if e := c.entrada.avanzar(p[:n]); e != nil {
		return 0, e
	}
	if texto := c.entrada.primerTexto(); texto != nil {
		c.programarCierre(texto)
	}
	return n, sinDirecciones(err)
}

// sinDirecciones: si falla la lectura de connection_init, Cosmo manda al cliente el texto
// del error, y el de net.OpError trae las IP internas. La causa conserva Timeout().
func sinDirecciones(err error) error {
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		return op.Err
	}
	return err
}

// SyscallConn: el netpoll de Cosmo necesita el descriptor del socket.
func (c *conexionWS) SyscallConn() (syscall.RawConn, error) {
	sc, ok := c.Conn.(syscall.Conn)
	if !ok {
		return nil, errors.New("conexión sin descriptor")
	}
	return sc.SyscallConn()
}

// contadorTramas sigue las cabeceras de las tramas (RFC 6455 §5.2) en el flujo de bytes, sin
// guardar el contenido, salvo el primer mensaje de texto si se pide.
type contadorTramas struct {
	max     int64
	cab     [14]byte // 2 + longitud extendida (8) + máscara (4)
	leidos  int      // bytes de cab ya recibidos
	saltar  int64    // contenido pendiente de la trama actual
	mensaje int64    // acumulado del mensaje, entre fragmentos
	fallo   error

	copiar  bool   // falta entregar el primer mensaje de texto
	texto   []byte // ese mensaje, sin máscara
	listo   bool   // ya está completo
	esTexto bool   // el mensaje en curso es de texto
	enUno   bool   // la trama actual es parte de uno de texto
	fin     bool   // y es la última
	pos     int    // bytes de la trama ya copiados
}

func (t *contadorTramas) avanzar(p []byte) error {
	for len(p) > 0 && t.fallo == nil {
		if t.saltar > 0 {
			n := min(t.saltar, int64(len(p)))
			t.guardar(p[:n])
			t.saltar -= n
			p = p[n:]
			continue
		}
		t.cab[t.leidos] = p[0]
		t.leidos++
		p = p[1:]
		if t.leidos >= 2 && t.leidos == t.largoCabecera() {
			t.fallo = t.trama()
			t.leidos = 0
		}
	}
	return t.fallo
}

// entreTramas: lo que pasó hasta ahora termina en el borde de una trama.
func (t *contadorTramas) entreTramas() bool { return t.saltar == 0 && t.leidos == 0 }

func (t *contadorTramas) guardar(p []byte) {
	if !t.copiar || !t.enUno || t.listo {
		return
	}
	mascara := t.cab[t.largoCabecera()-4:]
	for _, b := range p {
		if t.cab[1]&0x80 != 0 {
			b ^= mascara[t.pos&3]
		}
		t.texto = append(t.texto, b)
		t.pos++
	}
	t.listo = t.fin && int64(len(p)) == t.saltar
}

// primerTexto devuelve, una sola vez, el primer mensaje de texto completo.
func (t *contadorTramas) primerTexto() []byte {
	if !t.copiar || !t.listo {
		return nil
	}
	b := t.texto
	t.copiar, t.texto = false, nil
	return b
}

func (t *contadorTramas) largoCabecera() int {
	n := 2
	switch t.cab[1] & 0x7f {
	case 126:
		n += 2
	case 127:
		n += 8
	}
	if t.cab[1]&0x80 != 0 {
		n += 4
	}
	return n
}

func (t *contadorTramas) trama() error {
	largo := uint64(t.cab[1] & 0x7f)
	switch largo {
	case 126:
		largo = uint64(binary.BigEndian.Uint16(t.cab[2:4]))
	case 127:
		largo = binary.BigEndian.Uint64(t.cab[2:10])
	}
	if largo > uint64(t.max) { //nolint:gosec // G115: max > 0 (Provision)
		return errMensajeGrande
	}
	t.saltar = int64(largo) //nolint:gosec // G115: largo ≤ max
	t.pos = 0
	switch op := t.cab[0] & 0x0f; {
	case op&0x08 != 0:
		t.enUno = false
		return nil // control (ping, pong, close): va entre fragmentos y no suma
	case op != 0:
		t.esTexto = op == 1
	}
	t.enUno, t.fin = t.esTexto, t.cab[0]&0x80 != 0
	if t.mensaje += t.saltar; t.mensaje > t.max {
		return errMensajeGrande
	}
	if t.cab[0]&0x80 != 0 { // FIN
		t.mensaje = 0
	}
	return nil
}
