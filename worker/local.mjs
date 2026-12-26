// Runs the Worker on this computer with nothing but Node.js, for the tests. It imitates
// the few parts of the Workers runtime that the Worker uses:
//
//   SECRET_SHA256=... node local.mjs [PORT]
import { timingSafeEqual } from "node:crypto";
import { createServer } from "node:http";
import { registerHooks } from "node:module";
import { DatabaseSync } from "node:sqlite";
import { Readable } from "node:stream";

const runtime = "export class DurableObject { constructor(ctx, env) { this.ctx = ctx; this.env = env; } }";
registerHooks({
  resolve: (name, context, next) =>
    name === "cloudflare:workers" ? { url: "data:text/javascript," + encodeURIComponent(runtime), shortCircuit: true } : next(name, context),
});
crypto.subtle.timingSafeEqual ??= (a, b) => timingSafeEqual(a, b);

const { default: worker, Mailbox } = await import("./index.js");

const database = new DatabaseSync(":memory:");
function exec(query, ...values) {
  const statement = database.prepare(query);
  // Like the real one, this hands out the rows one by one.
  const rows = statement.columns().length > 0 ? statement.all(...values) : (statement.run(...values), []);
  return {
    [Symbol.iterator]: () => rows[Symbol.iterator](),
    one() {
      if (rows.length !== 1) throw new Error(`expected one row, got ${rows.length}`);
      return rows[0];
    },
  };
}
let timer;
const storage = {
  sql: { exec },
  async setAlarm(time) {
    clearTimeout(timer);
    timer = setTimeout(() => mailbox.alarm(), time - Date.now()).unref();
  },
};
const env = { SECRET_SHA256: process.env.SECRET_SHA256, MAILBOX: { getByName: () => mailbox } };
const mailbox = new Mailbox({ storage }, env);

const server = createServer(async (request, response) => {
  const hasBody = request.method !== "GET" && request.method !== "HEAD";
  const reply = await worker.fetch(
    new Request(`http://localhost${request.url}`, { method: request.method, body: hasBody ? Readable.toWeb(request) : undefined, duplex: "half" }), env);
  response.writeHead(reply.status, Object.fromEntries(reply.headers));
  response.end(Buffer.from(await reply.arrayBuffer()));
});
server.listen(Number(process.argv[2] ?? 8787), "127.0.0.1", () => console.log(`http://127.0.0.1:${server.address().port}/`));
