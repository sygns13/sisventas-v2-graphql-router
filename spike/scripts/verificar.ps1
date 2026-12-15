# Spike 13 T1: demostraciones automatizadas de (a)–(g) contra Cosmo Router 0.386.0.
# Requisitos: plataforma con identidad levantada (task up:identidad) y semilla sintética
# (task identidad:k6 -- semilla.js). Docker, mkcert. Escribe la evidencia en spike/evidencia/.
#
#   powershell -ExecutionPolicy Bypass -File scripts\verificar.ps1 [-SinConstruir] [-Mantener]
param(
    [switch]$SinConstruir, # no reconstruye las imágenes
    [switch]$Mantener      # deja el compose levantado y tmp/tokens.json (se borran por defecto)
)
# Continue: en PowerShell 5.1, con Stop el stderr de docker (2>&1) se vuelve error terminante.
# Los fallos se detectan por $LASTEXITCODE y throw.
$ErrorActionPreference = 'Continue'
$spike = Split-Path $PSScriptRoot -Parent
$plat = (Resolve-Path (Join-Path $spike '..\..\plataforma')).Path
Set-Location $spike
New-Item -ItemType Directory -Force tmp, evidencia | Out-Null

# Secretos: solo el admin del IdP (para preparar usuarios sintéticos), al entorno del proceso; nunca a archivos.
# NO se usa plataforma/.env como --env-file: define COMPOSE_PROJECT_NAME y metería el spike en el proyecto de plataforma.
foreach ($l in Get-Content (Join-Path $plat '.env')) {
    if ($l -match '^(SV_IDP_ADMIN_USER|SV_IDP_ADMIN_PASSWORD|SV_DOMINIO)=(.*)$') { Set-Item "env:$($Matches[1])" $Matches[2] }
}
$env:SV_CAROOT = (& mkcert -CAROOT)
$base = @('compose', '-p', 'sv-graphql-spike', '-f', 'compose.spike.yaml', '--env-file', (Join-Path $plat 'versions.env'))

function Invoke-Dc {
    & docker @base @args
    if ($LASTEXITCODE -ne 0) { throw "docker compose $($args -join ' ') → $LASTEXITCODE" }
}

function Save-Evidencia([string]$nombre, [string[]]$lineas) {
    $texto = $lineas -join "`n"
    if ($texto -match 'eyJ[A-Za-z0-9_-]{10,}\.') { throw "la evidencia $nombre contiene un JWT: no se guarda" }
    Set-Content -Encoding utf8 -Path "evidencia/$nombre.txt" -Value $texto
}

$resultados = [ordered]@{}
try {
    if ((docker inspect -f '{{.State.Health.Status}}' sisventas-v2-keycloak-1 2>$null) -ne 'healthy') {
        throw 'Keycloak no está healthy: task up:identidad (y task identidad:k6 -- semilla.js) en plataforma'
    }

    Write-Host '== (b) composición offline y diff' -ForegroundColor Cyan
    $salida = & docker run --rm -v "${spike}:/spike" node:22.24.0-alpine sh /spike/scripts/composicion.sh 2>&1 |
        Where-Object { $_ -notmatch 'npm (notice|warn)' } | ForEach-Object { "$_" }
    if ($LASTEXITCODE -ne 0) { Write-Host "composicion.sh salió con $LASTEXITCODE" }
    $salida | Write-Host
    Save-Evidencia 'b-composicion' $salida
    $resultados['b'] = if ($salida -contains 'COMPOSICION_OK') { 'OK' } else { 'FALLO' }

    if (-not $SinConstruir) { Invoke-Dc --profile pruebas build }

    Write-Host '== tokens reales de Keycloak' -ForegroundColor Cyan
    Remove-Item -Force tmp/tokens.json -ErrorAction SilentlyContinue
    $tk = & docker @base --profile pruebas run --rm --no-deps tokens 2>&1 | ForEach-Object { "$_" }
    $tk | Where-Object { $_ -notmatch 'eyJ' } | Write-Host
    if (-not (Test-Path tmp/tokens.json)) { throw 'tokens.js no escribió tmp/tokens.json' }

    $fases = [ordered]@{
        base   = '/config/config.yaml'
        prod   = '/config/config.yaml,/config/prod.yaml'
        global = '/config/config.yaml,/config/global.yaml'
        passthrough = '/config/config.yaml,/config/passthrough.yaml'
        sinexpiracion = '/config/config.yaml,/config/sinexpiracion.yaml'
    }
    foreach ($f in $fases.Keys) {
        Write-Host "== FASE=$f (CONFIG_PATH=$($fases[$f]))" -ForegroundColor Cyan
        $env:SV_SPIKE_CONFIG = $fases[$f]
        $env:FASE = $f
        Invoke-Dc up -d --force-recreate router
        if ($f -eq 'base') {
            # (a)/GQL-NF5: la red del spike es interna (sin salida); el router arrancó y sirve
            $interna = docker network inspect sv-graphql-spike_spike -f '{{.Internal}}'
            Write-Host "red sv-graphql-spike_spike interna: $interna"
        }
        $out = & docker @base --profile pruebas run --rm --no-deps verificador 2>&1 | ForEach-Object { "$_" }
        $ok = $LASTEXITCODE -eq 0
        $out | Write-Host
        $logs = & docker @base logs router 2>&1 | ForEach-Object { "$_" }
        Save-Evidencia "fase-$f" ($out + @('', '--- logs del router (WARN/ERROR) ---') +
            ($logs | Where-Object { $_ -match '"level":"(warn|error)"' }))
        $resultados[$f] = if ($ok) { 'OK' } else { 'FALLO' }
    }

    # (a) sin control plane: ningún intento de cosmo-cdn / controlplane / graphqlmetrics en los logs
    $logs = & docker @base logs router 2>&1 | ForEach-Object { "$_" }
    $llamadas = $logs | Where-Object { $_ -match 'cosmo-cdn|cosmo-cp|controlplane|graphqlmetrics|wundergraph\.com' }
    $resultados['a-sin-red-externa'] = if ($llamadas) { 'FALLO' } else { 'OK' }
}
finally {
    if (-not $Mantener) {
        & docker @base --profile pruebas down -v --remove-orphans 2>&1 | Out-Null
        Remove-Item -Force tmp/tokens.json -ErrorAction SilentlyContinue
    }
    Remove-Item env:SV_IDP_ADMIN_PASSWORD -ErrorAction SilentlyContinue
}

Write-Host "`n== Resumen" -ForegroundColor Cyan
$resultados.GetEnumerator() | ForEach-Object { '{0,-20} {1}' -f $_.Key, $_.Value } | Tee-Object -Variable resumen | Write-Host
Save-Evidencia 'resumen' $resumen
if ($resultados.Values -contains 'FALLO') { exit 1 }
