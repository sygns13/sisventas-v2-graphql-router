package svtenant

import (
	"bufio"
	"encoding/binary"
	"errors"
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
	return &conexionLimitada{Conn: c, cuenta: contadorTramas{max: e.max}}, rw, nil
}

type conexionLimitada struct {
	net.Conn
	cuenta contadorTramas
}

func (c *conexionLimitada) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if e := c.cuenta.avanzar(p[:n]); e != nil {
		return 0, e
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
func (c *conexionLimitada) SyscallConn() (syscall.RawConn, error) {
	sc, ok := c.Conn.(syscall.Conn)
	if !ok {
		return nil, errors.New("conexión sin descriptor")
	}
	return sc.SyscallConn()
}

// contadorTramas sigue las cabeceras de las tramas del cliente (RFC 6455 §5.2) en
// el flujo de bytes, sin guardar el contenido.
type contadorTramas struct {
	max     int64
	cab     [14]byte // 2 + longitud extendida (8) + máscara (4)
	leidos  int      // bytes de cab ya recibidos
	saltar  int64    // contenido pendiente de la trama actual
	mensaje int64    // acumulado del mensaje, entre fragmentos
	fallo   error
}

func (t *contadorTramas) avanzar(p []byte) error {
	for len(p) > 0 && t.fallo == nil {
		if t.saltar > 0 {
			n := min(t.saltar, int64(len(p)))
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
	if t.cab[0]&0x08 != 0 {
		return nil // control (ping, pong, close): va entre fragmentos y no suma
	}
	if t.mensaje += t.saltar; t.mensaje > t.max {
		return errMensajeGrande
	}
	if t.cab[0]&0x80 != 0 { // FIN
		t.mensaje = 0
	}
	return nil
}
