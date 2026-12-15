# mercury-sdk (Python)

Клиент Service API Mercury: опубликованные ассистенты (ключ `mk-…`) и процессы (ключ `mf-…`).
Только стандартная библиотека (`urllib`, `json`), Python ≥ 3.9.

Общее описание API, ошибок и лимитов — в [docs/sdk.md](../../docs/sdk.md).

## Установка

```sh
pip install ./sdk/python        # из корня репозитория
```

## Ассистент

```python
from mercury_sdk import Mercury, MercuryError

m = Mercury("https://mercury.example.com", "mk-…")

r = m.assistant.chat("Привет!", user="client-42", inputs={"name": "Анна"})
print(r["answer"], r["conversation_id"], r["usage"])

with m.assistant.stream("А подробнее?", user="client-42", conversation_id=r["conversation_id"]) as s:
    for ev in s:
        if ev["type"] == "delta":
            print(ev["text"], end="", flush=True)
        elif ev["type"] == "step":
            pass                      # шаг агента: ev["step"]["kind"] == "thought" | "tool"
        elif ev["type"] == "end":
            print("\n", ev["result"]["status"])
        elif ev["type"] == "error":
            print("ошибка:", ev["code"], ev["message"])   # после error может прийти end
```

События — словари с ключом `type`: `start` (`conversation_id`, `message_id`), `delta` (`text`),
`step` (`step`), `end` (`result`), `error` (`code`, `message`). Ответы сервера возвращаются как есть — `dict`.

- `user` обязателен (1–200 символов): разговоры хранятся отдельно для каждого конечного пользователя.
- `s.final()` дочитывает поток и возвращает итог с полным текстом в `answer`.
- Отдельного «стопа» у ассистента нет: `s.close()` (или выход из `with`, или Ctrl+C) закрывает соединение,
  сервер прекращает генерацию и сохраняет частичный ответ со статусом `stopped`.
- История: `m.assistant.conversations(user=…)`, `m.assistant.messages(conversation_id, user=…)`,
  `m.assistant.delete_conversation(conversation_id, user=…)`; описание: `m.assistant.info()`.

## Процесс

```python
f = Mercury("https://mercury.example.com", "mf-…").flows

res = f.run({"text": "Привет"})
print(res["status"], res["outputs"])        # succeeded | failed | stopped

with f.stream({"text": "Привет"}) as s:
    for ev in s:
        if ev["type"] == "node":
            print(ev["node"]["title"], ev["node"]["status"])
        elif ev["type"] == "delta":
            print(ev["text"], end="")
        elif ev["type"] == "done":
            print(ev["result"]["outputs"])

# Чат-процесс: нужны query и user.
c = f.run(query="Как дела?", user="client-42")
f.run(query="А ещё?", user="client-42", conversation_id=c["conversation_id"])
```

Остановка: `s.stop()` после события `start` (или `f.stop(run_id)`), затем придёт `done` со статусом `stopped`.
Закрытие потока тоже останавливает прогон.

## Ошибки

```python
try:
    m.assistant.chat("…", user="")
except MercuryError as e:
    e.status        # 401, 404, 409, 422, 429, …; 0 — ответа не было
    e.code          # "invalid_api_key", "validation", "rate_limited", "network_error", "stream_interrupted", …
    e.field         # для validation: "user", "query", "inputs.text"
    e.retry_after   # секунды из Retry-After (429, 503)
    e.body          # весь объект error от сервера
```

Клиент ничего не повторяет сам. `timeout` (по умолчанию 120 с) — на подключение и на каждое чтение сокета;
в потоке сервер шлёт пинг каждые 15 с.

## Тесты

```sh
cd sdk/python && python -m unittest -v      # против http.server в соседнем потоке, без сети
```
