// Búsqueda de productos de Nueva venta por Traefik (lo lanza busqueda_test.go): cuánto tarda de extremo a extremo (GQL-NF2).
// TOKEN, CONSULTA (documento), BUSCAR (lista JSON), ESTABLECIMIENTO y URL llegan por el entorno.
import http from 'k6/http';
import { Counter, Trend } from 'k6/metrics';

const busqueda = new Trend('busqueda', true);
const errores = new Counter('errores');
// 20/s: muy por encima de una tienda con varias cajas y por debajo de sv-ratelimit (100/s por IP).
const escenario = (exec, startTime, duration) => ({
  exec, startTime, duration, executor: 'constant-arrival-rate', rate: 20, timeUnit: '1s', preAllocatedVUs: 20,
});
export const options = {
  insecureSkipTLSVerify: true, // certificado de mkcert
  scenarios: { calentar: escenario('calentar', '0s', '5s'), medir: escenario('medir', '6s', '30s') },
};

const H = { headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${__ENV.TOKEN}` } };
const CUERPOS = JSON.parse(__ENV.BUSCAR).map((buscar) => JSON.stringify({
  query: __ENV.CONSULTA, variables: { buscar, establecimientoId: __ENV.ESTABLECIMIENTO },
}));

function buscar(serie) {
  const r = http.post(__ENV.URL, CUERPOS[Math.floor(Math.random() * CUERPOS.length)], H);
  const d = r.status === 200 ? r.json() : {};
  // Completa: 20 productos, con lo que pone cada subgrafo.
  const bien = !d.errors && d.data && d.data.productos.items.length === 20 && d.data.productos.items.every((p) =>
    p.existencias && p.promocionVigente && p.unidades.length === 2 && p.unidades.every((u) => u.precio));
  if (!bien) {
    errores.add(1);
    if (serie) console.error(`${r.status} ${String(r.body).slice(0, 500)}`);
  } else if (serie) serie.add(r.timings.duration);
}
export const calentar = () => buscar(null);
export const medir = () => buscar(busqueda);

export function handleSummary(d) {
  const m = d.metrics;
  const v = m.busqueda ? m.busqueda.values : {};
  const total = (x) => (x ? x.values.count : 0);
  return { stdout: JSON.stringify({
    med: v.med, p95: v['p(95)'], max: v.max, errores: total(m.errores), omitidas: total(m.dropped_iterations),
  }) + '\n' };
}
