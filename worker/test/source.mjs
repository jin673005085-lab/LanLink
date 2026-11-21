import { readFileSync } from "node:fs";
import { stripTypeScriptTypes } from "node:module";

// 测试与 Wrangler 使用同一份 TS 源码，不维护第二份 JS 实现。
export const source = stripTypeScriptTypes(readFileSync(new URL("../src/index.ts", import.meta.url), "utf8"), { mode: "transform" });
export const worker = await import(`data:text/javascript;base64,${Buffer.from(source).toString("base64")}`);
