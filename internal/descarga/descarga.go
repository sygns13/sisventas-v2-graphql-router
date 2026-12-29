// Package descarga baja los archivos publicados por otros repos que van dentro de la imagen.
package descarga

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

const maximo = 32 << 20

// Archivo baja una URL pública de GitHub.
func Archivo(url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req) //nolint:gosec // G704: quien llama arma la URL con una versión o un commit validados
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: estado %d", url, res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, maximo))
}
