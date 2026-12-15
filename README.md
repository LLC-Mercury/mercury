# Mercury

Платформа для ИИ-ассистентов, агентов и рабочих процессов, которая запускается где угодно: один бинарник, SQLite внутри, без Redis и без отдельных сервисов.

## Состояние: Этап 0 (фундамент)

Готово:

- Один процесс в режимах `all`, `api` и `worker`. Настройка через флаги или переменные `MERCURY_*`, логи в JSON (`slog`), `/healthz`, `/readyz`, `/metrics`, корректная остановка, `GOMEMLIMIT` из cgroup.
- SQLite (WAL) без CGO: отдельный пул на запись и пул на чтение, встроенные миграции.
- Встроенная очередь задач: lease, heartbeat, ретраи с backoff, дедупликация. Cron, который срабатывает ровно один раз даже на нескольких репликах.
- Шина событий и SSE с докачкой пропущенного по `Last-Event-ID`.
- Вход:
  - пароли — Argon2id с ограничением параллельных хэшей (бережёт RAM);
  - access JWT на 15 минут;
  - ротация refresh-токенов с обнаружением повторного использования;
  - CSRF (double-submit), проверка Origin, rate limit.
- Orbit (рабочие пространства) и роли участников (владелец, администратор, редактор, наблюдатель). Конвертное шифрование секретов: свой ключ данных на каждый Orbit.
- Приглашения в Orbit по ссылке:
  - ссылка действует 7 дней и привязана к почте;
  - роли можно менять, участников — удалять, из Orbit можно выйти;
  - изменения сразу видны всем, у кого открыта консоль;
  - токены приглашений не попадают в логи.
- Консоль: React и Vite, вшита в бинарник, ассеты отдаются заранее сжатыми (brotli и gzip). Языки RU и EN, светлая и тёмная тема, анимации на Motion.
- Dockerfile (distroless, amd64 и arm64), CI, скрипты замера ресурсов.

Ещё не сделано в рамках Этапа 0:

- поддержка Postgres (режим Scale) и генерация запросов через sqlc;
- отправка приглашений по почте (пока ссылку копируют вручную);
- проверка образа Docker на Linux;
- дизайн-система от дизайнера.

Нагрузочный сценарий лежит в `bench/k6/console.js`, но ещё не запускался.

## Замеры (Windows 11, `bench/measure.ps1`)

| Метрика | Цель | Факт |
|---|---|---|
| Холодный старт до `/healthz` | < 1 с | 27 мс внутри процесса; 0,14–0,6 с с учётом запуска из PowerShell |
| Память в простое | ≤ 40 МБ | 14 МБ (working set) |
| Размер бинарника с консолью | — | 12,3 МБ |

На Linux замер делает `bench/measure.sh`; в CI он запускается автоматически.

## Запуск

Нужны Go 1.27+ и Node 24+.

```powershell
cd web; npm ci; npm run build; cd ..
go build -o bin/mercury.exe ./cmd/mercury
.\bin\mercury.exe -data .\data
```

Откройте http://localhost:8080. При первом запуске Mercury создаёт `data/mercury.db` и `data/master.key`. **Этот ключ нельзя терять:** без него зашифрованные секреты не расшифровать. В продакшене передавайте его через `MERCURY_MASTER_KEY` (32 байта в base64).

Разработка интерфейса с горячей перезагрузкой: запустите бинарник, затем выполните `npm run dev` в `web/` и откройте http://localhost:5173. Запросы к `/api` проксируются на :8080.

Тесты:

```powershell
go test ./...
```

## Основные настройки

| Флаг | Переменная | По умолчанию | Описание |
|---|---|---|---|
| `-mode` | `MERCURY_MODE` | `all` | `all`, `api` или `worker` |
| `-addr` | `MERCURY_ADDR` | `:8080` | адрес HTTP |
| `-data` | `MERCURY_DATA_DIR` | `./data` | папка для базы и ключа |
| `-public-url` | `MERCURY_PUBLIC_URL` | `http://localhost:8080` | публичный адрес; при `https` cookie получают флаг `Secure` |
| `-allow-signup` | `MERCURY_ALLOW_SIGNUP` | `true` | открыта ли регистрация |
| `-trust-proxy` | `MERCURY_TRUST_PROXY` | `false` | доверять `X-Forwarded-For` |
| `-metrics-token` | `MERCURY_METRICS_TOKEN` | — | Bearer-токен для `/metrics` |
| `-workers` | `MERCURY_WORKERS` | 2×CPU, не больше 8 | число фоновых воркеров |

## Структура

```
cmd/mercury/        точка входа
internal/config     настройки
internal/store      SQLite, миграции
internal/identity   аккаунты, сессии, Orbit, роли
internal/secrets    конвертное шифрование
internal/jobs       очередь задач и cron
internal/events     шина событий для SSE
internal/httpapi    HTTP API, middleware
internal/web        встроенная консоль
web/                исходники консоли (React + Vite)
deploy/             Dockerfile
bench/              замеры ресурсов
docs/adr/           архитектурные решения
```
