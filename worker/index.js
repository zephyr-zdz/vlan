// The mailbox: a Cloudflare Worker through which the devices of a virtual LAN tell each
// other their addresses while their server is down. The messages are encrypted, and this
// Worker cannot read them. See docs/design.md, section 6; the client is internal/mailbox.
import { DurableObject } from "cloudflare:workers";

const keepFor = 10 * 60 * 1000; // longer than the interval at which devices renew messages
const maxBody = 256 * 1024;
const maxSenders = 100;
const maxMessages = 100;

const idFormat = /^[\w-]{22}$/;
const base64 = /^[A-Za-z0-9+/]*={0,2}$/;

export default {
  async fetch(request, env) {
    // The path is the password, so that nobody else can use up the free quota for storage.
    // This Worker knows only its hash.
    const given = await hash(new URL(request.url).pathname.slice(1));
    if (!same(given, String(env.SECRET_SHA256).toLowerCase())) {
      return new Response("not found\n", { status: 404 });
    }
    if (request.method !== "POST") {
      return new Response("use POST\n", { status: 405, headers: { Allow: "POST" } });
    }
    const text = await read(request.body, maxBody);
    if (text === null) return new Response("too large\n", { status: 413 });
    const message = parse(text);
    if (message === null) return new Response("bad request\n", { status: 400 });
    const sender = await hash(message.token);
    const reply = await env.MAILBOX.getByName("mailbox").exchange(sender, message.for, message.messages);
    return reply ? Response.json(reply) : new Response("full\n", { status: 507 });
  },
};

async function hash(text) {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
  return Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, "0")).join("");
}

// same takes the same time wherever two hashes differ.
function same(a, b) {
  const encoder = new TextEncoder();
  const [x, y] = [encoder.encode(a), encoder.encode(b)];
  return x.byteLength === y.byteLength && crypto.subtle.timingSafeEqual(x, y);
}

// read returns null if there is more than the limit.
async function read(body, limit) {
  if (!body) return "";
  const decoder = new TextDecoder();
  let text = "", size = 0;
  for await (const chunk of body) {
    size += chunk.byteLength;
    if (size > limit) return null;
    text += decoder.decode(chunk, { stream: true });
  }
  return text + decoder.decode();
}

// parse returns null unless everything has the expected form.
function parse(text) {
  let m;
  try {
    m = JSON.parse(text);
  } catch {
    return null;
  }
  if (typeof m?.token !== "string" || m.token.length < 40 || !base64.test(m.token)) return null;
  if (typeof m.for !== "string" || !idFormat.test(m.for)) return null;
  if (m.messages === undefined) return m;
  if (typeof m.messages !== "object" || m.messages === null || Array.isArray(m.messages)) return null;
  const entries = Object.entries(m.messages);
  const valid = ([to, body]) => idFormat.test(to) && typeof body === "string" && base64.test(body);
  return entries.length <= maxMessages && entries.every(valid) ? m : null;
}

// Mailbox keeps one row per sender, because the free quota counts rows.
export class Mailbox extends DurableObject {
  constructor(ctx, env) {
    super(ctx, env);
    this.sql = ctx.storage.sql;
    this.sql.exec("CREATE TABLE IF NOT EXISTS letters (sender TEXT PRIMARY KEY, messages TEXT NOT NULL, expires INTEGER NOT NULL) WITHOUT ROWID");
  }

  // exchange replaces the messages of a sender, if there are any, and returns those for
  // a recipient. It returns null if there are too many senders.
  async exchange(sender, recipient, messages) {
    const now = Date.now();
    if (messages) {
      this.sql.exec("DELETE FROM letters WHERE expires <= ?", now);
      const others = this.sql.exec("SELECT count(*) AS n FROM letters WHERE sender <> ?", sender).one().n;
      if (others >= maxSenders) return null;
      this.sql.exec("INSERT OR REPLACE INTO letters (sender, messages, expires) VALUES (?, ?, ?)", sender, JSON.stringify(messages), now + keepFor);
      // Nothing stays here after an outage.
      await this.ctx.storage.setAlarm(now + keepFor);
    }
    const reply = { stored: false, messages: [] };
    for (const row of this.sql.exec("SELECT sender, messages FROM letters WHERE expires > ?", now)) {
      if (row.sender === sender) reply.stored = true;
      const found = JSON.parse(row.messages);
      if (Object.hasOwn(found, recipient)) reply.messages.push(found[recipient]);
    }
    return reply;
  }

  // alarm comes when the latest message expires, so all of them have.
  async alarm() {
    this.sql.exec("DELETE FROM letters WHERE expires <= ?", Date.now());
  }
}
