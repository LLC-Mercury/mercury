# mercury-sdk (TypeScript / JavaScript)

Клиент Service API Mercury: опубликованные ассистенты (ключ `mk-…`) и процессы (ключ `mf-…`).
Без зависимостей, работает на глобальном `fetch`: Node.js ≥ 18, браузеры, Deno, Bun. Пакет — ESM с типами `.d.ts`.

Общее описание API, ошибок и лимитов — в [docs/sdk.md](../../docs/sdk.md).

## Установка

Пакет пока не опубликован в npm; соберите его из репозитория:

```sh
cd sdk/typescript
npm install
npm run build        # dist/index.js и dist/index.d.ts
npm pack             # mercury-sdk-0.1.0.tgz → npm install ./mercury-sdk-0.1.0.tgz
```

## Ассистент

```ts
import { Mercury, MercuryError } from "mercury-sdk";

const m = new Mercury({ baseUrl: "https://mercury.example.com", apiKey: process.env.MERCURY_KEY! });

// Ответ целиком.
const r = await m.assistant.chat({ query: "Привет!", user: "client-42", inputs: { name: "Анна" } });
console.log(r.answer, r.conversation_id, r.usage);

// Потоком. Ошибки до начала ответа (ключ, валидация, лимит) бросаются здесь.
const s = await m.assistant.stream({ query: "А подробнее?", user: "client-42", conversationId: r.conversation_id });
for await (const ev of s) {
  switch (ev.type) {
    case "start": break;                                  // ev.conversation_id, ev.message_id
    case "delta": process.stdout.write(ev.text); break;   // кусок текста
    case "step":  console.error(ev.step); break;          // шаг агента: thought или tool
    case "end":   console.log("\n", ev.result.status, ev.result.usage); break;
    case "error": console.error(ev.code, ev.message); break; // после error может прийти end
  }
}
```

- `user` обязателен: разговоры хранятся отдельно для каждого конечного пользователя (1–200 символов).
- `conversationId` продолжает разговор; без него начинается новый.
- `inputs` — значения переменных `{{…}}` из инструкции; список переменных даёт `m.assistant.info()`.
- `await s.final()` дочитывает поток и возвращает итог с полным текстом в `answer`.
- Отдельного «стопа» у ассистента нет: `s.abort()` (или ваш `AbortSignal` в `signal`) закрывает соединение,
  сервер прекращает генерацию и сохраняет частичный ответ со статусом `stopped`. Цикл `for await` после
  `abort()` завершается без ошибки.
- История: `m.assistant.conversations({ user })`, `m.assistant.messages({ user, conversationId })`,
  `m.assistant.deleteConversation({ user, conversationId })`.

## Процесс

```ts
const f = new Mercury({ baseUrl, apiKey: "mf-…" }).flows;

const res = await f.run({ inputs: { text: "Привет" } });
console.log(res.status, res.outputs);          // "succeeded" | "failed" | "stopped"

const s = await f.stream({ inputs: { text: "Привет" } });
for await (const ev of s) {
  if (ev.type === "node") console.error(ev.node.title, ev.node.status);
  if (ev.type === "delta") process.stdout.write(ev.text);   // текст шагов «Ответ»
  if (ev.type === "done") console.log(ev.result.outputs);
}

// Чат-процесс: нужны query и user, conversationId продолжает разговор.
const c = await f.run({ query: "Как дела?", user: "client-42" });
await f.run({ query: "А ещё?", user: "client-42", conversationId: c.conversation_id });
```

Остановка: `await s.stop()` (известен `run_id` после события `start`) или `await f.stop(runId)` —
затем придёт `done` со статусом `stopped`. `s.abort()` тоже останавливает прогон: сервер видит, что клиент ушёл.

## Ошибки

Все ошибки — `MercuryError`:

```ts
try {
  await m.assistant.chat({ query: "…", user: "" });
} catch (e) {
  if (e instanceof MercuryError) {
    e.status;      // 401, 404, 409, 422, 429, … ; 0 — ответа не было
    e.code;        // "invalid_api_key", "validation", "rate_limited", "network_error", "stream_interrupted", …
    e.field;       // для validation: "user", "query", "inputs.text"
    e.retryAfter;  // секунды из Retry-After (429, 503)
    e.body;        // весь объект error от сервера
  }
}
```

Клиент ничего не повторяет сам. Ошибка внутри потока приходит событием `error`; если поток оборвался без
финального события, итерация бросает `MercuryError` с кодом `stream_interrupted`.

## Тесты

```sh
cd sdk/typescript && npm install && npm test   # tsc + node --test против локального мок-сервера
```
