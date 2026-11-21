// 仅本机跨组件测试：虚拟 TURN 密码无法用于真实中继；此文件不能部署。
import { source } from "./source.mjs";
import { Miniflare, convertV4MiniflareOptions } from "miniflare";

const mf = new Miniflare(convertV4MiniflareOptions({
  modules: true, script: source, compatibilityDate: "2026-11-10",
  host: "127.0.0.1", port: Number(process.env.LANLINK_TEST_PORT || 18787),
  durableObjects: { ROOMS: { className: "Room", useSQLite: true }, GATE: { className: "Gate", useSQLite: true } },
  bindings: { TURN_KEY_ID: "local-test-only", TURN_API_TOKEN: "local-test-only" },
  outboundService: async request => {
    if (request.url !== "https://rtc.live.cloudflare.com/v1/turn/keys/local-test-only/credentials/generate-ice-servers") return new Response("测试不允许其他外部请求", { status: 403 });
    return Response.json({ iceServers: [{ urls: ["turn:turn.cloudflare.com:3478?transport=udp"], username: "test-only-invalid-user", credential: "test-only-invalid-password" }] }, { status: 201 });
  }
}));

console.log(`ready ${await mf.ready} (仅测试，TURN 为虚拟凭证)`);
for (const signal of ["SIGINT", "SIGTERM"]) process.once(signal, async () => { await mf.dispose(); process.exit(0); });
