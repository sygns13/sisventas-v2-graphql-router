package svtenant

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/astparser"

	"github.com/wundergraph/cosmo/router/core"
)

const (
	codigoAlias         = "TOO_MANY_ALIASES"
	codigoSinAutenticar = "UNAUTHENTICATED"
	claveFin            = "svtenant.fin"
)

// Middleware implementa core.RouterMiddlewareHandler. Cosmo solo limita los alias de los
// campos raíz (root_field_aliases); H-GQL-03 los limita en toda la operación.
func (m *Modulo) Middleware(ctx core.RequestContext, next http.Handler) {
	if msg := m.excesoAlias(ctx.Operation().Content()); msg != "" {
		core.WriteResponseError(ctx, core.NewHttpGraphqlError(msg, codigoAlias, http.StatusBadRequest))
		return
	}
	next.ServeHTTP(ctx.ResponseWriter(), ctx.Request())
}

// OnOriginRequest implementa core.EnginePreOriginHandler. Las operaciones de un WebSocket no
// pasan por Middleware ni por el deadline de RouterOnRequest: aquí se les aplican los dos,
// antes de llamar a cada subgrafo. El token se revisa por si el cierre en exp no llegó a
// programarse (expiracion_ws.go).
func (m *Modulo) OnOriginRequest(req *http.Request, ctx core.RequestContext) (*http.Request, *http.Response) {
	// OnOriginResponse lee el cuerpo, y Cosmo pide gzip.
	req.Header.Set("Accept-Encoding", "identity")
	if !websocket.IsWebSocketUpgrade(ctx.Request()) {
		return req, nil
	}
	if !m.vigente(ctx.Authentication()) {
		return req, respuestaJSON(http.StatusOK, cuerpoError(errTokenVencido.Error(), codigoSinAutenticar))
	}
	op := ctx.Operation()
	if msg := m.excesoAlias(op.Content()); msg != "" {
		return req, respuestaJSON(http.StatusOK, cuerpoError(msg, codigoAlias))
	}
	if op.Type() == core.OperationTypeSubscription {
		return req, nil // vive más que una petición; cada llamada conserva el corte de 2 s
	}
	// El contexto es de la operación: todas sus llamadas comparten el mismo fin.
	fin, ok := ctx.Get(claveFin)
	if !ok {
		fin = m.ahora().Add(m.timeout)
		ctx.Set(claveFin, fin)
	}
	c, cancel := context.WithDeadline(req.Context(), fin.(time.Time))
	context.AfterFunc(c, cancel) // el cuerpo se lee después de volver: se libera al vencer
	return req.WithContext(c), nil
}

// excesoAlias devuelve el mensaje de error si la operación (normalizada, sin fragmentos)
// pasa de MaxAlias.
func (m *Modulo) excesoAlias(operacion string) string {
	doc, rep := astparser.ParseGraphqlDocumentString(operacion)
	if rep.HasErrors() {
		return "La operación no se pudo revisar."
	}
	n := 0
	for i := range doc.Fields {
		if doc.FieldAliasIsDefined(i) {
			n++
		}
	}
	if n <= m.MaxAlias {
		return ""
	}
	return fmt.Sprintf("La operación tiene %d alias; el máximo es %d.", n, m.MaxAlias)
}

func cuerpoError(mensaje, codigo string) string {
	return fmt.Sprintf(`{"data":null,"errors":[{"message":%q,"extensions":{"code":%q}}]}`, mensaje, codigo)
}

func respuestaJSON(estado int, cuerpo string) *http.Response {
	return &http.Response{
		StatusCode:    estado,
		Status:        http.StatusText(estado),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(strings.NewReader(cuerpo)),
		ContentLength: int64(len(cuerpo)),
	}
}

var (
	_ core.RouterMiddlewareHandler = (*Modulo)(nil)
	_ core.EnginePreOriginHandler  = (*Modulo)(nil)
)
