import pg from "pg";

const db = new pg.Client();
await db.connect();
await db.query("insert into entries (text) values ('Hello from the seed script')");
await db.end();
