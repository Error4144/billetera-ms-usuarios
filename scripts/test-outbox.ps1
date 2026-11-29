param([string]$BuildCaFile = '')
$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
$variables = @('USUARIOS_KAFKA_TEST_PASSWORD','USUARIOS_TEST_DATABASE_URL','OUTBOX_TEST_KAFKA_BROKER','KAFKA_TEST_CONTROL_DIR')
$previous = @{}
foreach ($variable in $variables) { $previous[$variable] = [Environment]::GetEnvironmentVariable($variable,'Process') }
$container = $null
Push-Location -LiteralPath $repo
try {
    $env:USUARIOS_KAFKA_TEST_PASSWORD = [Guid]::NewGuid().ToString('N') + [Guid]::NewGuid().ToString('N')
    $env:USUARIOS_TEST_DATABASE_URL = 'postgresql://outbox_test:' + $env:USUARIOS_KAFKA_TEST_PASSWORD + '@postgres-test:5432/billetera_usuarios_test?sslmode=disable'
    $env:OUTBOX_TEST_KAFKA_BROKER = 'kafka:9092'
    $env:KAFKA_TEST_CONTROL_DIR = '/control'
    $control = Join-Path $repo ('.test-results/outbox/' + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Force -Path $control | Out-Null
    $buildOptions = @('--target','test','-t','billetera-ms-usuarios:outbox-test')
    if ($BuildCaFile) { $buildOptions += @('--secret',"id=build_ca,src=$BuildCaFile") }
    & docker --context desktop-linux build @buildOptions .
    if ($LASTEXITCODE -ne 0) { throw 'Test image build failed' }
    & docker --context desktop-linux compose -f compose.kafka-test.yaml up -d --wait
    if ($LASTEXITCODE -ne 0) { throw 'Test infrastructure failed' }
    $container = & docker --context desktop-linux run -d --network billetera-usuarios-kafka-test_default --env USUARIOS_TEST_DATABASE_URL --env OUTBOX_TEST_KAFKA_BROKER --env KAFKA_TEST_CONTROL_DIR --mount "type=bind,source=$control,target=/control" --mount "type=bind,source=$control,target=/reports" billetera-ms-usuarios:outbox-test go test -count=1 -v '-coverpkg=./internal/...,./migrations' '-coverprofile=/reports/coverage.out' ./...
    if ($LASTEXITCODE -ne 0) { throw 'Test runner failed to start' }
    $deadline = (Get-Date).AddMinutes(6)
    $stopped = $false; $restarted = $false
    while ((Get-Date) -lt $deadline) {
        if (-not $stopped -and (Test-Path -LiteralPath (Join-Path $control 'stop-broker'))) {
            & docker --context desktop-linux compose -f compose.kafka-test.yaml stop kafka
            if ($LASTEXITCODE -ne 0) { throw 'Could not stop isolated broker' }
            [IO.File]::WriteAllText((Join-Path $control 'broker-down'),'ready')
            $stopped = $true
        }
        if (-not $restarted -and (Test-Path -LiteralPath (Join-Path $control 'start-broker'))) {
            & docker --context desktop-linux compose -f compose.kafka-test.yaml up -d --wait kafka
            if ($LASTEXITCODE -ne 0) { throw 'Could not restart isolated broker' }
            [IO.File]::WriteAllText((Join-Path $control 'broker-up'),'ready')
            $restarted = $true
        }
        $running = & docker --context desktop-linux inspect --format '{{.State.Running}}' $container
        if ($running -eq 'false') { break }
        Start-Sleep -Milliseconds 500
    }
    $running = & docker --context desktop-linux inspect --format '{{.State.Running}}' $container
    if ($running -ne 'false') { throw 'Test runner timed out' }
    & docker --context desktop-linux logs $container 2>&1 | Tee-Object -FilePath (Join-Path $control 'tests.log')
    $exitCode = & docker --context desktop-linux inspect --format '{{.State.ExitCode}}' $container
    if ($exitCode -ne '0' -or -not $restarted) { throw 'Outbox/Kafka tests failed or recovery was not exercised' }
    Write-Output 'PASS: PostgreSQL + publicador + Kafka detenido/reiniciado + ambos eventos recibidos.'
} finally {
    if ($container) { & docker --context desktop-linux rm -f $container | Out-Null }
    & docker --context desktop-linux compose -f compose.kafka-test.yaml down --volumes
    foreach ($variable in $variables) { [Environment]::SetEnvironmentVariable($variable,$previous[$variable],'Process') }
    Pop-Location
}
