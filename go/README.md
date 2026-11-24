# AgentBox Go Core (`go/`)

Автономная высокопроизводительная реализация **AgentBox** на Go.
Объединяет в одном исполняемом файле (`agentbox.exe`) CLI-клиент, локальный воркер, фоновый TCP-мультиплексор (`bridge`), нативный SSH-клиент (`golang.org/x/crypto/ssh`) и сжатый бинарник `linux/amd64` воркера (`//go:embed`).

## Структура

- `cmd/agentbox/main.go` — единая точка входа (`CLI`, `worker --daemon`, `worker --ipc`, `--bridge-server`).
- `internal/cli/` — парсер команд CLI и набор тестов (`cli_test.go`).
- `internal/client/` — нативный Go SSH-клиент (`ssh_native.go`), фоновый мультиплексор (`bridge.go`), маршрутизация (`execute.go`) и двусторонняя синхронизация (`sync_client.go`).
- `internal/worker/` — файловые операции (`fs_ops.go`), параллельный поиск (`search.go`), нативный Go AST + Python AST (`outline.go`), выполнение команд и `.venv` (`exec.go`), фоновые задачи (`bg_tasks.go`), Git (`git_ops.go`) и SHA-256 манифесты (`sync_worker.go`).
- `internal/protocol/` — JSON-протокол с чанковой буферизацией (`ChunkedEventWriter`) и `//go:embed` для Linux-воркера.
- `internal/config/` — иерархическая загрузка `.agentbox.json`, управление `targets`/`tasks`, журнал аудита и генерация правил ИИ.

## Сборка и тестирование

```powershell
# Запуск нативных Go-тестов
go test -v ./...

# Сборка автономного бинарника (Linux-воркер + Windows клиент)
./build.ps1
```
