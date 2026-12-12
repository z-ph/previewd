import http from "node:http";
import pg from "pg";

const db = new pg.Pool(); // connects with the PG* environment variables

const page = (rows) => `<!doctype html>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width">
<title>Guestbook</title>
<h1>Guestbook, unapproved change</h1>
<form method="post"><input name="text" aria-label="Message" required maxlength="200"> <button>Sign</button></form>
<ul>${rows.map((r) => `<li>${escape(r.text)}</li>`).join("")}</ul>`;

const escape = (s) => s.replace(/[&<>"]/g, (c) => `&#${c.charCodeAt(0)};`);

async function handle(req, res) {
  if (req.method === "POST") {
    let body = "";
    for await (const chunk of req) {
      body += chunk;
      if (body.length > 4096) return res.writeHead(413).end();
    }
    const text = new URLSearchParams(body).get("text")?.slice(0, 200);
    if (text) await db.query("insert into entries (text) values ($1)", [text]);
    return res.writeHead(303, { location: "/" }).end();
  }
  const { rows } = await db.query("select text from entries order by id desc limit 50");
  res.writeHead(200, { "content-type": "text/html; charset=utf-8" }).end(page(rows));
}

await db.query("create table if not exists entries (id serial primary key, text text not null)");

const server = http.createServer((req, res) =>
  handle(req, res).catch((err) => {
    console.error(err);
    res.writeHead(500).end("internal error");
  }),
);
server.listen(3000, () => console.log("listening on 3000"));
process.on("SIGTERM", () => server.close(() => db.end()));
