import test from "node:test";
import assert from "node:assert/strict";
import { worker } from "./source.mjs";
const { equalSecret, normalizeICE, roomCode, validateSignal } = worker;
const to = "00000000-0000-4000-8000-000000000000";
const valid = input => validateSignal({ v: 1, ...input });

test("随机码、身份、版本和信令白名单边界", () => {
  for (let i=0;i<100;i++) assert.match(roomCode(), /^\d{6}$/);
  assert.equal(equalSecret("same","same"),true);
  assert.equal(equalSecret(undefined,"same"),false);
  assert.equal(equalSecret("samf","same"),false);
  const offer={type:"offer",to,sdp:{type:"offer",sdp:"v=0"}};
  assert.equal(valid(offer),true);
  assert.equal(validateSignal(offer),false);
  assert.equal(valid({...offer,v:2}),false);
  assert.equal(valid({...offer,sdp:{type:"answer",sdp:"v=0"}}),false);
  assert.equal(valid({...offer,sdp:{type:"offer",sdp:"x".repeat(49153)}}),false);
  assert.equal(valid({type:"ice",to,candidate:{candidate:"candidate:1",sdpMLineIndex:0}}),true);
  assert.equal(valid({type:"ice",to,candidate:{candidate:"candidate:1",sdpMLineIndex:-1}}),false);
  assert.equal(valid({type:"leave"}),true);
  for(const type of ["data","join","leave"]) assert.equal(valid({type,to}),false);
});

test("一小时凭证仅返回 Cloudflare 地址和必要字段", () => {
  const result=normalizeICE({iceServers:[
    {urls:"stun:stun.cloudflare.com:3478"},
    {urls:["turn:turn.cloudflare.com:3478?transport=udp"],username:"short-user",credential:"short-password",secret:"never-return"}
  ]});
  assert.equal(result.ttl,3600);
  assert.equal(result.iceServers[1].secret,undefined);
  assert.deepEqual(result.iceServers[0].urls,["stun:stun.cloudflare.com:3478"]);
  for(const iceServers of [[null],[{urls:["turn:attacker.test:3478"],username:"u",credential:"c"}],
    [{urls:["turn:turn.cloudflare.com:3478"]}],[{urls:["stun:stun.cloudflare.com:3478"]}]]) assert.throws(()=>normalizeICE({iceServers}));
});
