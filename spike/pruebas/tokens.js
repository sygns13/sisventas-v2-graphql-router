// Spike 13 T1: obtiene tokens REALES de Keycloak (login PKCE de sisventas-spa, como el navegador) para
// los usuarios sintéticos de identidad/pruebas/semilla.js y los escribe en /salida/tokens.json
// (spike/tmp/, fuera de git; se borra al terminar verificar.ps1). Reutiliza identidad/pruebas/lib.js (solo lectura).
// Requisito: `task up:identidad` y `task identidad:k6 -- semilla.js` en plataforma.
import { opcionesBase, verificar, U, TENANT_A, TENANT_B, adminToken, prepararUsuario, login, leerTenant, jwtPayload } from '/pruebas/lib.js';

export const options = opcionesBase;

function tokenDe(t, email, opts = {}) {
  const { pass } = prepararUsuario(t, email, opts.sinOtp ? { sinOtp: true } : {});
  const l = login(email, pass, opts.configurarOtp ? { configurarOtp: true } : {});
  verificar(`login ${email}`, l.estado === 'token', l.estado);
  return l.tokens ? l.tokens.access_token : null;
}

// En setup(): su valor llega a handleSummary como data.setup_data (las variables globales no se comparten).
export function setup() {
  const t = adminToken();
  const a = tokenDe(t, U.vendA);
  const b = tokenDe(t, U.adminB);
  // platform-admin: sin empresa (sin claim tenant); su rol exige TOTP, se configura en el login
  const p = tokenDe(t, U.plataforma, { sinOtp: true, configurarOtp: true });
  verificar('A tiene tenant A', a && leerTenant(jwtPayload(a)).tenantId === TENANT_A);
  verificar('B tiene tenant B', b && leerTenant(jwtPayload(b)).tenantId === TENANT_B);
  verificar('plataforma sin tenant', p && leerTenant(jwtPayload(p)).claves === 0);
  return { a, b, plataforma: p, tenantA: TENANT_A, tenantB: TENANT_B, iss: a ? jwtPayload(a).iss : null };
}

export default function () {}

export function handleSummary(data) {
  return data.setup_data ? { '/salida/tokens.json': JSON.stringify(data.setup_data) } : {};
}
