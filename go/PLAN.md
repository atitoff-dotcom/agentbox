# План полной миграции AgentBox на Go

## 1. Цели и ключевые принципы
- **Единый бинарник (`agentbox`)**: клиент CLI, локальный SSH-мост (`bridge`) и удаленный агент (`worker --daemon`) собраны в одном бинарнике без внешних зависимостей.
- **Максимальная скорость на медленном SSH-канале**:
  - Постоянный SSH-канал с zlib-сжатием (`ssh -C`).
  - Чанковая буферизация вывода (16–32 КБ или сброс каждые 15 мс вместо построчного `flush()`).
  - Умный автодеплой сжатого воркера (`worker-linux-<arch>-<sha256[:12]>.gz`): **0 байт и 0 лишних SSH-запросов**, если версия на сервере уже совпадает.
- **Гибридная работа с Python**:
  - Команда `agentbox py` (и `test`/`pip`) вызывает найденный `python3` из `.venv` проекта или системы как отдельный дочерний процесс.
  - AST-анализ и проверка синтаксиса `.py` файлов (`outline`, `get-fn`, `patch`) выполняются через компактный вызов `python3 -c` с fallback на встроенный парсер отступов Go, если `python3` отсутствует.
- **100% обратная совместимость**:
  - Сохраняются все CLI-команды, флаги, формат конфига `.agentbox.json`, рецепты `agentbox.md`, система бэкапов/откатов и совместимость с Windows Clipboard Bridge.

---

## 2. Структура проекта в папке `go/`

```text
go/
├── PLAN.md                     # Этот план
├── go.mod                      # Модуль ://github.com (только stdlib + минимальные пакеты)
├── Makefile / build.ps1        # Сборка Windows/Linux/macOS + вшивание worker-linux-*.gz
├── cmd/
│   └── agentbox/
│       └── main.go             # Точка входа: маршрутизация CLI / bridge-server / worker
├── internal/
│   ├── protocol/
│   │   ├── messages.go         # JSON-протокол запросов/ответов + чанковый буфер (16KB / 15ms)
│   │   └── deploy.go           # //go:embed сжатых воркеров + проверка/атомарная установка по SHA-256
│   ├── config/
│   │   └── config.go           # Загрузка .agentbox.json, targets, read-only guard, tasks, rules
│   ├── client/
│   │   ├── execute.go          # Маршрутизация local vs remote, нормализация путей, batch
│   │   ├── bridge.go           # Фоновый локальный TCP-сервер + постоянный SSH-процесс (detached на Windows)
│   │   └── sync_client.go      # Двусторонняя синхронизация status / push / pull с сервером
│   ├── worker/
│   │   ├── daemon.go           # Режимы --daemon и --ipc, диспетчер команд
│   │   ├── fs_ops.go           # view, tree, write, write-files, patch, patch-lines, rollback (с бэкапами)
│   │   ├── search.go           # Параллельный grep, find-fn, refs (горутины + игнор .git/node_modules)
│   │   ├── outline.go          # AST-парсер: нативный go/ast, скобочный лексер (JS/TS/C/Rust), внешний python3 ast для .py
│   │   ├── exec.go             # run, test (парсеры ошибок pytest/unittest/tsc/vitest/eslint), pip, py
│   │   ├── bg_tasks.go         # spawn, status, logs (-f), kill (кроссплатформенное управление процессами)
│   │   ├── git_ops.go          # git-status, diff, git-log, git-view, git-fn-history
│   │   ├── sync_worker.go      # Манифест SHA-256, .gitignore фильтр, упаковка/распаковка tar.gz
│   │   └── graphify.go         # Обертки graphify-install, graphify-build, graphify-query, graphify-open
│   └── cli/
│       ├── parser.go           # Разбор всех команд и флагов CLI + форматирование шаблонов task
│       └── clipboard_bridge.go # Интеграция с Windows Clipboard Bridge (если переносим и его в Go)
```

---

## 3. Архитектурные решения для скорости по SSH

### 3.1. Нулевой оверхед при старте SSH-демона
1. В `agentbox.exe` через `//go:embed` вшивается сжатый gzip-бинарник `worker-linux-amd64.gz` (и при необходимости `arm64`).
2. Имя файла на сервере включает префикс хэша: `~/.agentbox/worker-go-<hash12>`.
3. Мост сразу запускает единую команду:
   `ssh -C -T -o BatchMode=yes -o ServerAliveInterval=15 host "~/.agentbox/worker-go-<hash12> worker --daemon || exit 127"`
4. Если бинарник нужной версии уже на сервере — демон стартует за **~2 мс** без лишних проверок `sha256sum`.
5. Если код возврата `127` — клиент определяет `uname -m`, заливает поток через `mkdir -p ~/.agentbox && gzip -d > ~/.agentbox/worker-go-<hash12>.tmp && chmod +x ... && mv ...`, удаляет старые `worker-go-*` и запускает демон.

### 3.2. Чанковый стриминг вместо построчного `flush()`
- Вместо отправки каждого `fmt.Println` отдельным JSON-сообщением в `DaemonEventWriter` вводится `ChunkedEventWriter`:
  - Накапливает stdout/stderr в буфер до **16 КБ** или до срабатывания таймера **15 мс**.
  - Отправляет один сжатый SSH-пакет на десяток/сотню строк вывода.
  - На канале с высоким RTT (100–300 мс) это сокращает время выполнения `tree`, `grep`, `diff` и `view` с секунд до одного раундтрипа.

---

## 4. Поэтапный план реализации (7 спринтов)

- **Этап 0: Подготовка окружения**
  - Установить Go (`winget install GoLang.Go` или с go.dev/dl).
  - Инициализировать `go.mod` в `go/` и настроить скрипт кросс-сборки (`build.ps1`: сборка `linux/amd64` -> `gzip` -> сборка `windows/amd64` с `//go:embed`).
- **Этап 1: Протокол, конфиг и ядро воркера (`fs_ops` + `daemon`)**
  - Реализовать `internal/protocol` (JSON-фреймы + `ChunkedEventWriter`).
  - Реализовать `internal/config` (чтение `.agentbox.json`, targets, `read-only` защита, recipes).
  - Реализовать базовые файловые команды: `view`, `tree`, `write`, `write-files`, `patch`, `patch-lines`, `rollback` (с сохранением бэкапов и проверкой синтаксиса через `python3 -c` для `.py`).
- **Этап 2: Быстрый поиск и AST (`search` + `outline`)**
  - Параллельный `grep` (обычный и `-F`), `find-fn`, `refs` на горутинах с учетом `.gitignore`.
  - `outline` и `get-fn`: нативный `go/ast` для `.go`, гибридный вызов `python3` AST для `.py` (с fallback), быстрый скобочный лексер для JS/TS/Rust/C++.
- **Этап 3: Выполнение команд, фоновые задачи и Git (`exec` + `bg_tasks` + `git_ops`)**
  - `run`, `py` (поиск `.venv` + запуск внешнего `python3`), `pip`, `test` (умный экстрактор ошибок для pytest/unittest/tsc/vitest/eslint).
  - `spawn`, `status`, `logs` (включая `-f`), `kill`.
  - `git-status`, `diff`, `git-log`, `git-view`, `git-fn-history`.
- **Этап 4: Синхронизация (`sync`) и `batch`**
  - Быстрый подсчет SHA-256 манифеста в горутинах, фильтрация по `.gitignore`, упаковка/распаковка `tar.gz` в памяти (`sync status`, `push`, `pull`).
  - Последовательное выполнение `batch` внутри одного вызова воркера.
- **Этап 5: Клиент, SSH-мост и автодеплой (`client` + `bridge`)**
  - Реализовать `bridge` (локальный TCP-сокет + постоянный процесс `ssh -C` с корректным detach на Windows через `CREATE_NO_WINDOW | DETACHED_PROCESS`).
  - Реализовать автодеплой `worker-go-<hash12>` через `//go:embed` + fallback на `--ipc`.
  - Команды `daemon status`, `daemon stop`, `cp` (между local и любыми targets).
- **Этап 6: Полный CLI и совместимость с тестами**
  - Собрать полный CLI-парсер (`internal/cli`), идентичный текущему `cli.py` (включая `target`, `rules`, `init-rules`, `task`, `stats`, `audit`, `graphify-*`).
  - Прогнать существующий набор тестов из `tests/` (через адаптер `AGENTBOX_BIN=go/agentbox.exe`) для 100% проверки совместимости.
- **Этап 7: Замена бинарника и финализация**
  - Заменить корневой `agentbox.exe` на собранный Go-бинарник, обновить `README.md` / `CLI.md`.
