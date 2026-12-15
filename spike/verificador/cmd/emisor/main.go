// Emisor de tokens de PRUEBA del spike 13 T1 (red interna del compose, nunca expuesto).
// Genera una clave RSA en memoria al arrancar (no se guarda) y firma tokens a pedido, para lo que el
// realm de Keycloak no permite sin tocarlo: expiración en segundos y audiencia ajena.
//
//	GET /jwks.json
//	GET /firmar?exp=<seg>&aud=<aud>&tenant=<uuid>&sub=<s>&clave=<buena|ajena>
package main

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"log"
	"math/big"
	"net/http"
	"strconv"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const kid = "spike-emisor-1"

func main() {
	buena, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Fatal(err)
	}
	ajena, err := rsa.GenerateKey(rand.Reader, 2048) // no publicada en el JWKS
	if err != nil {
		log.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	jwks := map[string]any{"keys": []map[string]any{{
		"kty": "RSA", "kid": kid, "alg": "RS256", "use": "sig",
		"n": b64(buena.N.Bytes()), "e": b64(big.NewInt(int64(buena.E)).Bytes()),
	}}}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jwks)
	})
	mux.HandleFunc("GET /firmar", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		exp, _ := strconv.Atoi(q.Get("exp"))
		aud := q.Get("aud")
		if aud == "" {
			aud = "sisventas-api"
		}
		claims := jwt.MapClaims{
			"iss": "spike-emisor", "aud": aud, "sub": q.Get("sub"),
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Duration(exp) * time.Second).Unix(),
		}
		if t := q.Get("tenant"); t != "" {
			claims["tenant"] = map[string]any{t: map[string]any{}}
		}
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		tok.Header["kid"] = kid
		clave := buena
		if q.Get("clave") == "ajena" {
			clave = ajena
		}
		s, err := tok.SignedString(clave)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		_, _ = w.Write([]byte(s))
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	srv := &http.Server{Addr: ":9000", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
