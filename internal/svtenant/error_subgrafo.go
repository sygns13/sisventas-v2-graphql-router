package svtenant

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"

	"go.uber.org/zap"

	"github.com/wundergraph/cosmo/router/core"
)

// Cosmo pone default_extension_code solo a los errores GraphQL del subgrafo. Un corte
// por tiempo, un subgrafo caído o una respuesta que no es GraphQL salen sin
// extensions.code, que H-GQL-05 exige. Aquí se cambian por un error GraphQL.
const errorSubgrafo = `{"data":null,"errors":[{"message":"El servicio no está disponible.","extensions":{"code":"DOWNSTREAM_SERVICE_ERROR"}}]}`

const maxCuerpoError = 1 << 20

// OnOriginResponse implementa core.EnginePostOriginHandler. nil = respuesta sin cambios.
func (m *Modulo) OnOriginResponse(resp *http.Response, ctx core.RequestContext) *http.Response {
	estado := http.StatusBadGateway
	if resp != nil {
		if esGraphQL(resp) {
			return nil
		}
		estado = resp.StatusCode
		_ = resp.Body.Close()
	}
	// La causa solo queda en el log.
	ctx.Logger().Error("subgrafo sin respuesta GraphQL", zap.Int("estado", estado), zap.Error(ctx.Error()))
	return &http.Response{
		StatusCode:    estado,
		Status:        http.StatusText(estado),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(strings.NewReader(errorSubgrafo)),
		ContentLength: int64(len(errorSubgrafo)),
	}
}

// esGraphQL: application/problem+json (los 401 y 503 de los servicios) no lo es. Con un
// estado de error exige además `errors`: Cosmo solo mostraría el estado, sin código.
func esGraphQL(resp *http.Response) bool {
	tipo, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || (tipo != "application/json" && tipo != "application/graphql-response+json") {
		return false
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return true
	}
	cuerpo, err := io.ReadAll(io.LimitReader(resp.Body, maxCuerpoError))
	var g struct {
		Errors []json.RawMessage `json:"errors"`
	}
	if err != nil || json.Unmarshal(cuerpo, &g) != nil || len(g.Errors) == 0 {
		return false
	}
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(cuerpo))
	return true
}

var _ core.EnginePostOriginHandler = (*Modulo)(nil)
