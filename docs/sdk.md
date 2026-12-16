# Service API: клиенты, CLI и примеры

Опубликованного ассистента или процесс Mercury можно вызывать из своих программ по API-ключу.
В репозитории есть три клиента, которые повторяют API один в один:

| Что | Где | Зависимости |
| --- | --- | --- |
| TypeScript / JavaScript | [`sdk/typescript`](../sdk/typescript) | нет, глобальный `fetch` (Node ≥ 18, браузер, Deno, Bun) |
| Python | [`sdk/python`](../sdk/python) | только стандартная библиотека, Python ≥ 3.9 |
| CLI `mercuryctl` | [`cmd/mercuryctl`](../cmd/mercuryctl) | Go, стандартная библиотека |

## Ключи

- **`mk-…`** — ключ ассистента. Создаётся на вкладке «API» ассистента, работает с его опубликованной версией.
- **`mf-…`** — ключ процесса. Создаётся на вкладке «API» процесса, запускает его опубликованную версию.

Ключ показывается один раз, на сервере хранится только хэш. Передаётся заголовком
`Authorization: Bearer <ключ>`. Удалённый ключ сразу перестаёт работать (`401 invalid_api_key`).

## Справочник API

Все пути — от адреса сервера, например `https://mercury.example.com`. Тела запросов — JSON;
**неизвестные поля отклоняются** (`400 bad_request`), поэтому клиенты шлют только перечисленные ниже поля.

### Ассистент (`mk-…`)

| Метод и путь | Что делает |
| --- | --- |
| `GET /api/v1/service/app` | `{name, greeting, variables[], variable_specs[]}` — имя, приветствие, имена переменных инструкции и их описания (`name`, `label`, `type`, `required`, `default`, `options`) |
| `POST /api/v1/service/chat` | вопрос; ответ потоком SSE (по умолчанию) или одним JSON |
| `POST /api/v1/service/completion` | генератор текста: `{inputs: {поле: значение}, user?, variation_of?, stream?}`; один результат, потоком SSE (по умолчанию) или одним JSON. `GET /service/app` у такого приложения возвращает `mode: "completion"` |
| `GET /api/v1/service/conversations?user=…` | `{data: [{id, title, inputs, created_at, updated_at}]}` — до 100, свежие сверху |
| `GET /api/v1/service/conversations/{id}/messages?user=…` | `{data: [{id, query, answer, status, model, tokens_in, tokens_out, latency_ms, cost, citations?, steps?, created_at, …}]}` — по порядку, до 1000 |
| `DELETE /api/v1/service/conversations/{id}?user=…` | удалить разговор, `204` |

Тело `POST /chat`:

| Поле | Тип | |
| --- | --- | --- |
| `query` | string | вопрос, обязателен (до 20 000 символов) |
| `user` | string | ваш ID конечного пользователя, обязателен (1–200 символов); разговоры разделены по нему |
| `conversation_id` | string | продолжить разговор; без него начинается новый |
| `inputs` | object string→string | значения переменных `{{…}}` инструкции, нужны при начале разговора. Пустое значение заменяется значением по умолчанию; без обязательного поля ответ `422 {"error": {"code": "missing_variable", "field": "…"}}`, значение не из списка вариантов или не число — `422 invalid_variable` |
| `stream` | bool | `true` по умолчанию; `false` — один JSON после окончания ответа |

Ответ без потока (и событие `message_end`):
`{conversation_id, message_id, status: "done"|"stopped"|"error", answer, usage: {input_tokens, output_tokens}, cost, latency_ms, model?, fallback?, citations?, steps?, annotated?}`.

События потока:

| `event:` | `data:` |
| --- | --- |
| `start` | `{conversation_id, message_id}` |
| `message` | `{delta}` — кусок текста |
| `step` | шаг агента `{id, kind: "thought"|"tool", text?, tool?, title?, source?, args?, output?, status?: "running"|"done"|"error", ms?}`. После `thought` уже показанный текст был «мыслями вслух», а не ответом; шаг `tool` приходит дважды с одним `id`: `running`, затем итог |
| `message_end` | итог, как ответ без потока, но с пустым `answer` (текст уже пришёл кусками) |
| `error` | `{code, message}` — сбой после начала ответа; за ним может прийти `message_end` со статусом `error` |

Строки-комментарии `: ping` раз в 15 секунд держат соединение. **Остановки отдельным запросом у ассистента нет:**
закройте соединение — сервер прекратит генерацию и сохранит частичный ответ со статусом `stopped`.

#### Пачки: генератор текста по строкам CSV

Один запрос — до 200 строк. Сервер ведёт пачку сам, пока вы опрашиваете её ход; закрывать соединение не нужно.
Колонки CSV — поля формы генератора (регистр не важен, лишние колонки игнорируются, обязательные без значения по умолчанию должны быть).
Лимиты и проверка файла те же, что на публичной странице: до 200 строк, до 512 КБ, файл проходит проверку безопасности
(исполняемые файлы, скрипты и не-текст отклоняются с `file_rejected`).

| Метод и путь | Что делает |
| --- | --- |
| `POST /api/v1/service/completion/batches?user=…` | запустить пачку; `201` с ходом: `{id, status, file_name, total, done, failed, columns, rows[]}` |
| `GET /api/v1/service/completion/batches?user=…` | свои пачки (до 20, свежие сверху) и `limits: {rows, csv_kb}` |
| `GET /api/v1/service/completion/batches/{id}?user=…` | ход: статус и строки (в строке ответ обрезан до фрагмента) |
| `GET /api/v1/service/completion/batches/{id}/results.csv?user=…` | результаты целиком: колонки формы, `result`, `status`, `error` |
| `POST /api/v1/service/completion/batches/{id}/stop?user=…` | остановить: строки, что ещё не начались, не запускаются; `204` |
| `POST /api/v1/service/completion/batches/{id}/resume?user=…` | «дозапустить»: выполнить только невыполненные строки остановленной или прерванной пачки |
| `GET /api/v1/service/completion/template.csv` | шаблон CSV: заголовок из полей формы и строка-пример |

Тело запуска — любое из трёх:

- `Content-Type: text/csv` — сам CSV; имя файла в `?file_name=` или в `Content-Disposition: …; filename=…`;
- `multipart/form-data` — файл в поле `file` (необязательные поля `user`, `file_name`);
- `application/json` — `{"file_name": "leads.csv", "csv": "product,tone\ntea,fun\n", "user": "client-42"}`.

```bash
curl -X POST "https://mercury.example/api/v1/service/completion/batches?user=client-42" \
  -H "Authorization: Bearer mk-…" -H "Content-Type: text/csv" --data-binary @leads.csv
curl "https://mercury.example/api/v1/service/completion/batches/$ID?user=client-42" -H "Authorization: Bearer mk-…"
curl -o results.csv "https://mercury.example/api/v1/service/completion/batches/$ID/results.csv?user=client-42" -H "Authorization: Bearer mk-…"
```

Правила:

- **Версия.** Пачка идёт по опубликованной версии, как и обычный вызов `completion`.
- **Конечный пользователь.** `user` (по умолчанию `anonymous`) задаёт, чья это пачка: читать, останавливать и дозапускать её может только он же.
  Каждая строка попадает в журнал приложения как обычный запуск этого пользователя с источником `api`.
- **Одна пачка на ключ.** Пока у ключа идёт пачка (для любого `user`), следующая получает `409 batch_running`. У другого ключа того же приложения своя очередь.
  Лимит запросов (600 в минуту на ключ) действует и здесь.
- **Статусы пачки:** `running`, `done`, `stopped`, `interrupted`. `interrupted` — сервер перезапустили во время работы:
  готовые строки сохранены, остальные помечены `stopped`. `resume` берёт только строки без результата (`pending`, `running`, `stopped`);
  строки, не прошедшие проверку полей формы (`failed`), и готовые не трогаются. У пачки, которой нечего дозапускать или которая ещё идёт, ответ `409 nothing_to_resume`.
- **IP-политики.** Эти пути входят в точку доступа `api`: если у приложения для неё заданы политики, запрос с другого адреса получит `403 ip_not_allowed`.
- **Ошибки файла:** `422 validation` с `field: "file"` и `reason`: `empty`, `bad_csv`, `no_columns`, `missing_column`, `duplicate_column`, `no_rows`, `too_many_rows`, `too_large`;
  `422 file_rejected` — файл не прошёл проверку безопасности; `415 unsupported_media_type` — тело не CSV, форма и не JSON.

### Процесс (`mf-…`)

| Метод и путь | Что делает |
| --- | --- |
| `POST /api/v1/service/flows/run` | запустить опубликованную версию; SSE по умолчанию или один JSON |
| `POST /api/v1/service/flows/runs/{run_id}/stop` | остановить идущий прогон, `204`; закончившийся или чужой — `404` |

Тело `POST /flows/run`:

| Поле | Тип | |
| --- | --- | --- |
| `inputs` | object | значения полей шага «Начало» (числа можно строкой; поле типа json — значением или строкой JSON) |
| `query` | string | вопрос; обязателен для чат-процесса |
| `conversation_id` | string | продолжить разговор чат-процесса |
| `user` | string | ID конечного пользователя (до 120 символов); обязателен для чат-процесса |
| `stream` | bool | `true` по умолчанию |

Итог (ответ без потока и событие `done`):
`{run_id, conversation_id?, status: "succeeded"|"failed"|"stopped"|"waiting", outputs, answer?, error?, error_code?, error_node?, waits?, usage, cost?, steps, elapsed_ms}`.
Обратите внимание: неудачный прогон — это **`200`** со `status: "failed"`, а не HTTP-ошибка.

`status: "waiting"` — прогон дошёл до шага «Ждать человека» и стоит на паузе: он не закончен и не провален. В `waits` — кого и где ждут: `[{id, node_id, title, link, expires_at}]`, `link` — форма, которую заполняет человек. Когда человек ответит, прогон продолжится на сервере сам. В TypeScript это тип `RunStatus` и поле `waits?: RunWait[]`, в Python — те же ключи словаря.

События потока:

| `event:` | `data:` |
| --- | --- |
| `start` | `{run_id, conversation_id}` (`conversation_id` пуст у обычного процесса) |
| `node` | шаг `{id, node_id, node_type, title, parent?, iteration?, status: running|succeeded|failed|skipped|stopped|retrying, attempt, inputs?, outputs?, logs?, error?, handle?, tokens_in?, tokens_out?, started_at, ms, seq}` |
| `message` | `{delta}` — текст шагов «Ответ» |
| `done` | итог прогона |
| `error` | `{code, message}` — внутренний сбой; `done` после него не приходит |

Разрыв соединения тоже останавливает прогон.

### MCP

`POST /mcp` с тем же ключом: ключ ассистента даёт MCP-инструмент `ask`, ключ процесса — `run`
(подробнее в README). Схема `inputs` инструмента `ask` берёт типы, варианты (`enum`), значения по умолчанию и обязательные поля из описания переменных; ошибка в значении приходит как результат с `isError` и `structuredContent: {code, field}`. Клиенты из этого раздела MCP не используют — для MCP подключайте любой MCP-клиент.

## Ошибки и лимиты

Ошибка до начала ответа — обычный JSON:

```json
{"error": {"code": "validation", "message": "name the end user (1-200 characters)", "field": "user", "reason": "required"}}
```

| Статус | Коды | Когда |
| --- | --- | --- |
| 400 | `bad_request` | тело не JSON или в нём неизвестное поле |
| 401 | `invalid_api_key` | нет ключа, не тот префикс, ключ неизвестен или удалён |
| 402 | `spend_limit_reached` | исчерпан месячный лимит расходов орбиты |
| 404 | `not_found` | нет такого разговора у этого `user`, нет такого прогона |
| 409 | `assistant_not_published`, `flow_not_published`, `assistant_not_configured`, `local_only`, `batch_running`, `nothing_to_resume` | нечего запускать или настройки не позволяют |
| 422 | `validation` (+ `field`, `reason`), `flow_invalid` (+ `issues`), `agent_step_limit`, `provider_key_invalid`, `egress_blocked`, … | неверные поля запроса или проблема настройки |
| 429 | `rate_limited` (+ `Retry-After: 60`), `provider_rate_limited` | лимит запросов на ключ или лимит провайдера модели |
| 502 | `provider_*` | провайдер модели ответил ошибкой |
| 503 | `busy` (+ `Retry-After: 2`) | сервер перегружен, повторите позже |

Лимит Service API — **600 запросов в минуту на ключ** с запасом в 120 подряд (тот же счётчик у `/mcp`).
Клиенты ничего не повторяют сами, но отдают `Retry-After`: `retryAfter` (TS), `retry_after` (Python);
CLI печатает его в сообщении об ошибке.

Во всех клиентах ошибка — `MercuryError` с полями `status`, `code`, `message`, `field`. `status = 0` означает,
что ответа сервера не было: `network_error` (не удалось соединиться) или `stream_interrupted` (поток оборвался
до финального события). Событие `error` внутри потока клиенты отдают как обычное событие; `final()` превращает
его в `MercuryError`.

## Примеры

### curl

```sh
# Ответ целиком
curl -s https://mercury.example.com/api/v1/service/chat \
  -H "Authorization: Bearer $MERCURY_KEY" -H "Content-Type: application/json" \
  -d '{"query": "Привет!", "user": "client-42", "stream": false}'

# Потоком (-N выключает буферизацию)
curl -N https://mercury.example.com/api/v1/service/chat \
  -H "Authorization: Bearer $MERCURY_KEY" -H "Content-Type: application/json" \
  -d '{"query": "Привет!", "user": "client-42"}'

# Процесс
curl -s https://mercury.example.com/api/v1/service/flows/run \
  -H "Authorization: Bearer $MERCURY_FLOW_KEY" -H "Content-Type: application/json" \
  -d '{"inputs": {"text": "Привет"}, "stream": false}'
```

### TypeScript

```ts
import { Mercury } from "mercury-sdk";

const m = new Mercury({ baseUrl: "https://mercury.example.com", apiKey: "mk-…" });
const s = await m.assistant.stream({ query: "Привет!", user: "client-42" });
for await (const ev of s) if (ev.type === "delta") process.stdout.write(ev.text);

const flow = new Mercury({ baseUrl: "https://mercury.example.com", apiKey: "mf-…" }).flows;
console.log((await flow.run({ inputs: { text: "Привет" } })).outputs);
```

Подробнее — [sdk/typescript/README.md](../sdk/typescript/README.md).

### Python

```python
from mercury_sdk import Mercury

m = Mercury("https://mercury.example.com", "mk-…")
with m.assistant.stream("Привет!", user="client-42") as s:
    for ev in s:
        if ev["type"] == "delta":
            print(ev["text"], end="", flush=True)

flow = Mercury("https://mercury.example.com", "mf-…").flows
print(flow.run({"text": "Привет"})["outputs"])
```

Подробнее — [sdk/python/README.md](../sdk/python/README.md).

### CLI `mercuryctl`

```sh
go build -o mercuryctl ./cmd/mercuryctl     # или: go install ./cmd/mercuryctl
export MERCURY_URL=https://mercury.example.com

# Ассистент: ответ потоком в stdout, ID разговора — в stderr
MERCURY_KEY=mk-… mercuryctl chat -user client-42 "Привет!"
MERCURY_KEY=mk-… mercuryctl chat -user client-42 -c <conversation> "А подробнее?"

# Процесс: ход шагов — в stderr, результат — в stdout
MERCURY_KEY=mf-… mercuryctl run -i text=Привет -i count:=3
MERCURY_KEY=mf-… mercuryctl run -i text=Привет -json      # весь итог одним JSON

# Чат-процесс: chat с ключом mf- или run -q
MERCURY_KEY=mf-… mercuryctl chat "Как дела?"

mercuryctl version
```

- Адрес и ключ — флагами `-url`, `-key` или переменными `MERCURY_URL`, `MERCURY_KEY`. Префикс ключа решает,
  что вызывается: `mk-` — ассистент, `mf-` — процесс (`run` принимает только `mf-`).
- `-i name=value` — текст; `-i name:=JSON` — значение JSON (число, список, объект). У ассистента — только текст.
- `-user` по умолчанию `cli`.
- **Ctrl+C** останавливает работу на сервере: у процесса — запросом `stop` (и дочитывает итог `stopped`),
  у ассистента — закрытием соединения (частичный ответ сохраняется).
- Если прогон ждёт человека, `run` пишет в stderr `run is waiting for a person: <ссылка>` (по строке на каждую ожидающую форму) и выходит с кодом `0`.
- Коды выхода: `0` — успех или прогон ждёт человека; `1` — ошибка API, неудачный или остановленный прогон; `2` — ошибка в аргументах.

## Тесты (для CI)

Все наборы работают без сети — против локальных мок-серверов.

```sh
# Go, включая CLI
go vet ./... && go test ./...
go test ./cmd/mercuryctl          # только CLI

# TypeScript: сборка tsc + node --test
cd sdk/typescript && npm ci && npm test

# Python: unittest против http.server
cd sdk/python && python -m unittest -v
```

Шаги для GitHub Actions, если понадобится отдельная задача:

```yaml
  sdk:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-node@v4
        with: { node-version: 24 }
      - run: npm ci && npm test
        working-directory: sdk/typescript
      - uses: actions/setup-python@v5
        with: { python-version: "3.9" }
      - run: python -m unittest -v
        working-directory: sdk/python
```

## Чего в Service API пока нет

- Остановки ответа ассистента отдельным запросом (только закрытием соединения) и возобновления потока.
- Списка прогонов и разговоров процесса по ключу `mf-…`, удаления разговора чат-процесса по ключу.
- Пагинации списков разговоров (до 100) и сообщений (до 1000).
- Оценок ответов (лайк/дизлайк) по ключу.
