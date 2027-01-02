// A scripted stand-in for Ollama's streaming /api/chat, so the E2E test
// drives the real agent loop without a model. It answers from the latest
// message:
//   - a user message containing E2E_EDIT: two FileEdit calls, one changing
//     excel_serial.py and one creating test_ai.py;
//     E2E_EDIT_BOTH changes excel_calendar.py as the second edit;
//   - a user message containing E2E_CODE: a code block, which the chat can
//     put into the open file;
//   - a user message containing E2E_READ: a FileRead of excel_serial.py;
//   - a user message containing E2E_TESTS: a RunTests of excel_serial.py;
//   - a user message containing E2E_SLOW: "w1 w2 … w20", a word at a time
//     over about 2.5 seconds;
//   - a user message containing E2E_PAUSE: "w1 … w10", and after a
//     POST /__continue "w11 … w20";
//   - a tool result: a short text reply that ends the turn.
// Every tool result it receives is recorded; GET /__tool_results returns
// them so the test can see what the backend workspace held, and
// POST /__reset clears them at the start of a test.
import http from "node:http";

const EDIT_PATH = "excel_serial.py";
const EDIT_OLD = "MIN_SERIAL = 1\n";
const EDIT_NEW = "MIN_SERIAL = 1  # e2e: approved edit\n";
const NEW_PATH = "test_ai.py";
const NEW_CONTENT = "def test_ai_file():\n    assert True\n";

// Lets a paused reply go on.
let goOn = () => {};

const port = Number(process.env.FAKE_OLLAMA_PORT ?? 11435);
const toolResults = [];

function reply(messages) {
  const last = messages[messages.length - 1];
  if (last?.role === "tool") {
    return { content: "Done." };
  }
  const text = [...messages].reverse().find((m) => m.role === "user")?.content ?? "";
  if (text.includes("E2E_EDIT")) {
    return {
      content: "",
      tool_calls: [
        {
          function: {
            name: "FileEdit",
            arguments: { path: EDIT_PATH, old_text: EDIT_OLD, new_text: EDIT_NEW },
          },
        },
        {
          function: {
            name: "FileEdit",
            arguments: text.includes("E2E_EDIT_BOTH")
              ? {
                  path: "excel_calendar.py",
                  old_text: "from __future__ import annotations\n",
                  new_text: "from __future__ import annotations  # e2e: calendar\n",
                }
              : { path: NEW_PATH, new_text: NEW_CONTENT },
          },
        },
      ],
    };
  }
  if (text.includes("E2E_CODE")) {
    return { content: "```python\nMIN_SERIAL = 1  # from the chat\n```" };
  }
  if (text.includes("E2E_SLOW")) {
    return { content: Array.from({ length: 20 }, (_, i) => `w${i + 1} `) };
  }
  if (text.includes("E2E_PAUSE")) {
    const words = (from) => Array.from({ length: 10 }, (_, i) => `w${from + i} `).join("");
    return { content: [words(1), new Promise((resolve) => (goOn = resolve)), words(11)] };
  }
  if (text.includes("E2E_READ")) {
    return {
      content: "",
      tool_calls: [{ function: { name: "FileRead", arguments: { path: EDIT_PATH } } }],
    };
  }
  if (text.includes("E2E_TESTS")) {
    return {
      content: "",
      tool_calls: [{ function: { name: "RunTests", arguments: { path: EDIT_PATH } } }],
    };
  }
  return { content: "Okay." };
}

function readBody(req) {
  return new Promise((resolve, reject) => {
    let data = "";
    req.on("data", (c) => (data += c));
    req.on("end", () => resolve(data));
    req.on("error", reject);
  });
}

const server = http.createServer(async (req, res) => {
  if (req.method === "GET" && req.url === "/") {
    res.end("fake ollama");
    return;
  }
  if (req.method === "GET" && req.url === "/__tool_results") {
    res.setHeader("Content-Type", "application/json");
    res.end(JSON.stringify(toolResults));
    return;
  }
  if (req.method === "POST" && req.url === "/__reset") {
    toolResults.length = 0;
    res.end();
    return;
  }
  if (req.method === "POST" && req.url === "/__continue") {
    goOn();
    res.end();
    return;
  }
  if (req.method === "POST" && req.url === "/api/chat") {
    const body = JSON.parse(await readBody(req));
    const messages = body.messages ?? [];
    const last = messages[messages.length - 1];
    if (last?.role === "tool") {
      // A turn can end with several tool messages; record each one.
      for (let i = messages.length - 1; i >= 0 && messages[i].role === "tool"; i--) {
        toolResults.push({ tool_name: messages[i].tool_name, content: messages[i].content });
      }
    }
    const { content, tool_calls } = reply(messages);
    res.setHeader("Content-Type", "application/x-ndjson");
    // A list of pieces is written slowly, anything else at once.
    for (const piece of [content].flat()) {
      if (piece instanceof Promise) {
        await piece;
        continue;
      }
      const message = { role: "assistant", content: piece, tool_calls };
      res.write(JSON.stringify({ message, done: false }) + "\n");
      if (Array.isArray(content)) await new Promise((r) => setTimeout(r, 125));
    }
    res.end(
      JSON.stringify({
        message: { role: "assistant", content: "" },
        done: true,
        done_reason: "stop",
        prompt_eval_count: 1,
        eval_count: 1,
      }) + "\n",
    );
    return;
  }
  res.statusCode = 404;
  res.end();
});

server.listen(port, () => {
  console.log(`fake ollama listening on ${port}`);
});
