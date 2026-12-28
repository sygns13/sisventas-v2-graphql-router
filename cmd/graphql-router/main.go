// graphql-router: Cosmo Router (versión fijada en go.mod) + el módulo svtenant
// (13-graphql-lectura design §1). La configuración sale de CONFIG_PATH.
//
//	graphql-router        arranca el router
//	graphql-router salud  healthcheck del contenedor (la imagen no tiene shell)
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"time"

	routercmd "github.com/wundergraph/cosmo/router/cmd"

	"github.com/sygns13/sisventas-v2-graphql-router/internal/arranque"
	_ "github.com/sygns13/sisventas-v2-graphql-router/internal/svtenant"
)

func main() {
	// Sin argumentos de Cosmo: `-config` saltaría la verificación de arranque.
	switch {
	case len(os.Args) == 2 && os.Args[1] == "salud":
		if err := salud(); err != nil {
			fmt.Fprintln(os.Stderr, "salud:", err)
			os.Exit(1)
		}
		return
	case len(os.Args) > 1:
		fmt.Fprintln(os.Stderr, "uso: graphql-router [salud]")
		os.Exit(2)
	}
	if err := arranque.Preparar(); err != nil {
		fmt.Fprintln(os.Stderr, "arranque:", err)
		os.Exit(1)
	}
	routercmd.Main()
}

func salud() error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+arranque.DireccionLocal()+"/health/ready", nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("estado %d", res.StatusCode)
	}
	return nil
}
