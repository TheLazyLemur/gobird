// Runs a script with ego's SDK, which finds here the globalThis.ego that ego's own browser would give it.
import { connect } from "node:net";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { pathToFileURL } from "node:url";
import vm from "node:vm";

const [socketPath, sdkPath, ...rest] = process.argv.slice(2);
const socket = connect(socketPath);
const waiting = new Map();
let last = 0, space, dead;

socket.write("ego\n");
socket.on("error", (e) => fail(`is gobird running? ${e.message}`));
socket.on("close", () => fail("gobird ended the connection"));
function fail(message) {
  dead = message;
  for (const { resolve } of waiting.values()) resolve({ error: message, code: "EGO_BROWSER_UNAVAILABLE" });
  waiting.clear();
}
let text = "";
socket.setEncoding("utf8");
socket.on("data", (chunk) => {
  text += chunk;
  for (let end; (end = text.indexOf("\n")) >= 0; text = text.slice(end + 1)) receive(JSON.parse(text.slice(0, end)));
});
function receive(m) {
  if (m.cdp) return void ego.onCDPMessage?.(JSON.stringify(m.cdp));
  if (m.failed) return void ego.onSendCDPMessageError?.(m.failed, m.code);
  waiting.get(m.id)?.resolve(m);
  waiting.delete(m.id);
  if (!waiting.size) socket.unref();
}

function invalid(message) {
  return Object.assign(new TypeError(message), { error_code: "EGO_INVALID_ARGUMENT" });
}
function send(m) {
  socket.write(JSON.stringify({ ...m, space }) + "\n");
}
function call(op, args) {
  if (dead) return Promise.resolve({ error: dead, error_code: "EGO_BROWSER_UNAVAILABLE" });
  return new Promise((resolve) => {
    waiting.set(++last, { resolve });
    socket.ref();
    send({ id: last, op, args });
  }).then(({ result, error, code }) => (error ? { error, error_code: code } : result));
}
// types: s for a string, S for one that is not empty, n for a number, and ? after those that can be left out.
const method = (op, types = "") => (...args) => {
  const wanted = types.match(/.\??/g) ?? [];
  if (args.length > wanted.length) throw invalid(`${op} takes ${wanted.length} arguments`);
  wanted.forEach((type, i) => {
    if (args[i] === undefined && type[1]) return;
    const ok = type[0] === "n" ? typeof args[i] === "number" : typeof args[i] === "string" && (type[0] === "s" || args[i]);
    if (!ok) throw invalid(`${op}: argument ${i + 1} is not valid`);
  });
  return call(op, args);
};

const ego = (globalThis.ego = {
  getBrowserVersion: method("getBrowserVersion"),
  useTaskSpace(...args) {
    if (args.length !== 1 || typeof args[0] !== "number") throw invalid("useTaskSpace takes the id of a task space");
    return (space = args[0]);
  },
  listProfiles: method("listProfiles"),
  listTaskSpaces: method("listTaskSpaces"),
  createTaskSpace: method("createTaskSpace", "Ss?"),
  claimTaskSpace: method("claimTaskSpace", "ns?"),
  closeTaskSpace: method("closeTaskSpace"),
  completeTaskSpace: method("completeTaskSpace"),
  handOffTaskSpace: method("handOffTaskSpace"),
  takeOverTaskSpace: method("takeOverTaskSpace"),
  setAgentTaskState: method("setAgentTaskState", "s"),
  animationHighlightMouseToPosition: method("animationHighlightMouseToPosition", "nn"),
  createTab: method("createTab", "s"),
  // Ours, which sdk.js calls where it has no clipboard of its own.
  async beginPaste(content) {
    const r = await call("setClipboard", [typeof content === "string" ? { text: content } : content]);
    if (r?.error) throw new Error(r.error);
    return { finish: () => call("restoreClipboard", []) };
  },
  listTabs: method("listTabs"),
  async snapshot(options = {}) {
    const r = await call("snapshot", [options]);
    if (r?.error) throw Object.assign(new Error(r.error), { error_code: r.error_code });
    return r;
  },
  sendCDPMessage(text) {
    if (typeof text !== "string") throw invalid("sendCDPMessage takes a string");
    if (dead) throw Object.assign(new TypeError(dead), { error_code: "EGO_CDP_CHANNEL_UNAVAILABLE" });
    const message = JSON.parse(text);
    if (message.method === "Runtime.evaluate") {
      const { kind, error } = parse(String(message.params?.expression));
      if (error) {
        const exception = { type: "object", subtype: "error", className: "SyntaxError", description: `SyntaxError: ${error}` };
        const result = { result: exception, exceptionDetails: { exceptionId: 1, text: "Uncaught", lineNumber: 0, columnNumber: 0, exception } };
        return void setImmediate(() => ego.onCDPMessage?.(JSON.stringify({ id: message.id, sessionId: message.sessionId, result })));
      }
      message.params.kind = kind;
    }
    send({ op: "cdp", message });
  },
});

// parse tells an expression from statements, as only the first can run on pages that forbid eval.
function parse(code) {
  try {
    new vm.Script(`(async()=>(${code}\n))`);
    // An object in braces is a block to evaluate, as in Chrome, but no one writes one here.
    return { kind: "expression" };
  } catch {}
  try {
    new vm.Script(code);
    return { kind: "statements" };
  } catch (e) {
    return { error: e.message };
  }
}

// The SDK takes the process that started it for the browser, and keeps the names of pages for that one.
const instance = await call("instance", []);
if (instance.error) {
  console.error(instance.error);
  process.exit(1);
}
Object.defineProperty(process, "ppid", { value: instance });

const code = rest[0] === "-e" ? rest[1] : readFileSync(rest[0] ?? 0, "utf8");
globalThis.require = createRequire(pathToFileURL(process.cwd() + "/"));
process.exitCode = 0;
const sdk = await import(pathToFileURL(sdkPath));
try {
  const AsyncFunction = (async () => {}).constructor;
  try {
    new vm.Script(`(async()=>{${code}\n})`, { filename: "script" });
  } catch (e) {
    throw new SyntaxError(e.stack.split("\n").slice(0, 4).join("\n"));
  }
  await new AsyncFunction(code)();
} catch (e) {
  console.error(e?.stack ?? String(e));
  process.exitCode = 1;
}
socket.unref();
