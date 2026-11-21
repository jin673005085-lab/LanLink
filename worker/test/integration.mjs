import test from "node:test";
import assert from "node:assert/strict";
import { Miniflare, convertV4MiniflareOptions } from "miniflare";
import { source } from "./source.mjs";
import { request as httpRequest } from "node:http";

function inbox(ws) {
  const queue=[],pending=[];
  ws.addEventListener("message",event=>{const data=JSON.parse(event.data);if(pending.length)pending.shift()(data);else queue.push(data);});
  return async()=>queue.length?queue.shift():await Promise.race([
    new Promise(resolve=>pending.push(resolve)),
    new Promise((_,reject)=>{const timer=setTimeout(()=>reject(new Error("等待信令超时")),5000);timer.unref();})
  ]);
}

// 仅测试构建有管理入口，显式验证对象重建及两小时空房计时。
const helpers=`
export class TestRoom extends Room {
  async fetch(request) {
    const path=new URL(request.url).pathname;
    if(path==="/test/state")return Response.json({meta:this.metadata(),count:this.metadata()?this.members(this.metadata()).length:0,offline:this.sql.exec("SELECT id, expires FROM offline").toArray()});
    if(path==="/test/restore"){
      const url=new URL(request.url);url.pathname="/ws";
      return new Room(this.ctx,this.env).fetch(new Request(url,request));
    }
    if(path==="/test/expire"){
      this.sql.exec("UPDATE offline SET expires = ?",Date.now()-1);
      await new Room(this.ctx,this.env).alarm();return new Response("ok");
    }
    if(path==="/test/reconstruct"){
      const {from,message}=await request.json();const fresh=new Room(this.ctx,this.env);
      const ws=fresh.members(fresh.metadata()).find(peer=>peer.deserializeAttachment().id===from);
      await fresh.webSocketMessage(ws,JSON.stringify(message));return new Response("ok");
    }
    if(path==="/test/age"){
      const meta=this.metadata();meta.emptySince=Date.now()-ROOM_IDLE_MS-1;this.save(meta);
      await this.alarm();return Response.json(this.metadata());
    }
    return super.fetch(request);
  }
}
export default {
  async fetch(request,env){
    const url=new URL(request.url),match=/^\\/test\\/(\\d{6})\\/(state|age|reconstruct|join|restore|expire)$/.exec(url.pathname);
    if(match){url.pathname=match[2]==="join"?"/ws":"/test/"+match[2];url.searchParams.set("room",match[1]);return env.ROOMS.get(env.ROOMS.idFromName(match[1])).fetch(new Request(url,request));}
    return production.fetch(request,env);
  }
};`;

async function harness(t){
  let turnCalls=0;
  const mf=new Miniflare(convertV4MiniflareOptions({
    modules:true,script:source.replace("export default {","const production = {")+helpers,compatibilityDate:"2026-11-10",stripCfConnectingIp:false,
    durableObjects:{ROOMS:{className:"TestRoom",useSQLite:true},GATE:{className:"Gate",useSQLite:true}},
    bindings:{TURN_KEY_ID:"test-key",TURN_API_TOKEN:"server-only-secret"},
    outboundService:async request=>{
      assert.equal(request.url,"https://rtc.live.cloudflare.com/v1/turn/keys/test-key/credentials/generate-ice-servers");
      assert.equal(request.headers.get("Authorization"),"Bearer server-only-secret");
      assert.deepEqual(await request.json(),{ttl:3600});turnCalls++;
      return Response.json({iceServers:[{urls:["turn:turn.cloudflare.com:3478?transport=udp"],username:"temporary-user",credential:"temporary-password"}]},{status:201});
    }
  }));
  const sockets=[];
  const entry=await mf.ready;
  // Miniflare 5 beta 的 dispatchFetch 被拒绝 Upgrade 会遗留 socket，直接读取真实 HTTP 拒绝响应。
  const rejectedUpgrade=(path,headers={})=>new Promise((resolve,reject)=>{
    const req=httpRequest(new URL(path,entry),{agent:false,headers:{Upgrade:"websocket",Connection:"Upgrade",...headers}},res=>{
      let body="";res.on("data",chunk=>{body+=chunk;});res.on("end",()=>resolve({status:res.statusCode,body:JSON.parse(body)}));res.on("error",reject);
    });req.on("error",reject);req.end();
  });
  t.after(async()=>{
    await Promise.all(sockets.map(ws=>ws.readyState>=2?undefined:new Promise(resolve=>{
      ws.addEventListener("close",resolve,{once:true});try{ws.close(1000,"测试结束");}catch{resolve();}const timer=setTimeout(resolve,1000);timer.unref();
    })));await mf.dispose();
  });
  const call=(path,options={})=>mf.dispatchFetch(`https://lanlink.test${path}`,{...options,headers:{"CF-Connecting-IP":"192.0.2.10",...options.headers}});
  const create=async()=>{const res=await call("/rooms",{method:"POST"});assert.equal(res.status,201);return await res.json();};
  const connect=async(room,role="guest",bypass=false,previous=null,restore=false,extra="")=>{
    let path=bypass?`/test/${room.room}/${restore?"restore":"join"}?role=${role}`:`/ws?room=${room.room}&role=${role}`;
    if(previous)path+=`&resume=${previous.joined.self}`;
    path+=extra;
    const token=previous?.joined.token??(role==="host"?room.hostToken:null);
    const res=await call(path,{headers:{Upgrade:"websocket",...(token?{Authorization:`Bearer ${token}`}:{})}});
    assert.equal(res.status,101);const ws=res.webSocket,read=inbox(ws);sockets.push(ws);ws.accept();
    const joined=await read();assert.equal(joined.v,1);assert.equal(joined.type,"join");return{ws,read,joined};
  };
  const send=(member,message)=>member.ws.send(JSON.stringify({v:1,...message}));
  const turn=(room,token,body={v:1,room:room.room})=>call("/turn-credentials",{method:"POST",headers:{Authorization:`Bearer ${token}`,"Content-Type":"application/json"},body:JSON.stringify(body)});
  const state=async room=>await(await call(`/test/${room.room}/state`)).json();
  const waitEmpty=async room=>{for(let i=0;i<100;i++){const s=await state(room);if(s.count===0&&s.meta?.emptySince)return s;await new Promise(resolve=>setTimeout(resolve,10));}assert.fail("最后离开后没有开始空房计时");};
  const waitOffline=async(room,id)=>{for(let i=0;i<100;i++){const s=await state(room);if(s.offline.some(peer=>peer.id===id))return s;await new Promise(resolve=>setTimeout(resolve,10));}assert.fail("断线身份未持久化");};
  return{call,create,connect,send,turn,state,waitEmpty,waitOffline,rejectedUpgrade,turnCalls:()=>turnCalls};
}

test("版本化 WS、whoami、TURN TTL/鉴权、成员和 IP 限流",{timeout:60000},async t=>{
  const h=await harness(t);
  const who=await h.call("/whoami",{cf:{country:"JP",asOrganization:"Test ISP"}});
  assert.deepEqual(await who.json(),{v:1,ip:"192.0.2.10",country:"JP",asOrganization:"Test ISP"});
  assert.equal((await h.call("/whoami?v=2")).status,426);
  assert.equal((await h.call("/ws?room=bad",{headers:{Upgrade:"websocket"}})).status,400);
  const room=await h.create();assert.match(room.room,/^\d{6}$/);assert.equal(room.v,1);
  assert.equal((await h.call(`/ws?room=${room.room}&role=host`,{headers:{Upgrade:"websocket",Authorization:"Bearer wrong"}})).status,403);
  const host=await h.connect(room,"host"),guest=await h.connect(room);await host.read();
  assert.equal(guest.joined.host,host.joined.self);
  assert.deepEqual(guest.joined.peers,[{id:host.joined.self,role:"host"}]);
  h.send(guest,{type:"offer",to:host.joined.self,from:"forged",sdp:{type:"offer",sdp:"v=0"},payload:"game-data"});
  const offer=await host.read();assert.equal(offer.from,guest.joined.self);assert.equal(offer.v,1);assert.equal(offer.payload,undefined);
  h.send(host,{type:"answer",to:guest.joined.self,sdp:{type:"answer",sdp:"v=0"}});assert.equal((await guest.read()).type,"answer");
  h.send(guest,{type:"ice",to:host.joined.self,candidate:{candidate:"candidate:1"}});assert.equal((await host.read()).type,"ice");
  assert.equal((await h.turn(room,"wrong")).status,401);
  const credentials=await h.turn(room,guest.joined.token);assert.equal(credentials.status,200);assert.equal(credentials.headers.get("Cache-Control"),"no-store");
  assert.deepEqual(await credentials.json(),{v:1,ttl:3600,iceServers:[{urls:["turn:turn.cloudflare.com:3478?transport=udp"],username:"temporary-user",credential:"temporary-password"}]});
  assert.equal((await h.turn(room,guest.joined.token)).status,429);assert.equal(h.turnCalls(),1);
  assert.equal((await h.turn(room,guest.joined.token,{v:2,room:room.room})).status,400);
  assert.equal((await h.call("/turn-credentials",{method:"POST",body:"x".repeat(2049)})).status,400);
  h.send(guest,{type:"leave"});assert.equal((await host.read()).type,"leave");assert.equal((await h.turn(room,guest.joined.token)).status,401);
  const bad=await h.connect(room);await host.read();h.send(bad,{type:"data",to:host.joined.self});assert.equal((await bad.read()).type,"error");await host.read();
  const spam=await h.connect(room);await host.read();
  for(let i=0;i<1025;i++)h.send(spam,{type:"ice",to:"00000000-0000-4000-8000-000000000000",candidate:{candidate:"candidate:1"}});
  assert.equal((await spam.read()).type,"error");await host.read();
  for(let i=0;i<4;i++)await h.create();assert.equal((await h.call("/rooms",{method:"POST"})).status,429);
  assert.equal((await h.call("/rooms",{method:"POST",headers:{"CF-Connecting-IP":"192.0.2.11"}})).status,201);
  for(let i=0;i<7;i++)await h.call("/ws?room=000000",{headers:{Upgrade:"websocket"}});
  assert.equal((await h.call("/ws?room=000000",{headers:{Upgrade:"websocket"}})).status,429);
});

test("八人、串房、Hibernation 重建、最后离开计时与两小时无人清理",{timeout:60000},async t=>{
  const h=await harness(t),a=await h.create(),b=await h.create();
  const hostA=await h.connect(a,"host",true),hostB=await h.connect(b,"host",true);
  const guestA=await h.connect(a,"guest",true),guestB=await h.connect(b,"guest",true);await hostA.read();await hostB.read();
  h.send(guestA,{type:"offer",to:hostB.joined.self,sdp:{type:"offer",sdp:"outside"}});
  h.send(guestB,{type:"offer",to:hostB.joined.self,sdp:{type:"offer",sdp:"inside"}});assert.equal((await hostB.read()).sdp.sdp,"inside");
  const restore=await h.call(`/test/${a.room}/reconstruct`,{method:"POST",body:JSON.stringify({from:guestA.joined.self,message:{v:1,type:"offer",to:hostA.joined.self,sdp:{type:"offer",sdp:"restored"}}})});
  assert.equal(restore.status,200);await restore.text();assert.equal((await hostA.read()).sdp.sdp,"restored");
  for(let i=0;i<6;i++)await h.connect(a,"guest",true);
  const ninth=await h.rejectedUpgrade(`/ws?room=${a.room}`);assert.equal(ninth.status,409);
  const active=await(await h.call(`/test/${a.room}/age`)).json();assert.equal(active.emptySince,null);assert.equal((await h.state(a)).count,8);
  h.send(hostB,{type:"leave"});assert.equal((await guestB.read()).type,"leave");assert.equal((await h.state(b)).meta.emptySince,null);
  h.send(guestB,{type:"leave"});const empty=await h.waitEmpty(b);assert.ok(Date.now()-empty.meta.emptySince<5000);
  assert.equal((await h.turn(b,guestB.joined.token)).status,401);
  const returned=await h.connect(b,"host",true);assert.equal((await h.state(b)).meta.emptySince,null);
  h.send(returned,{type:"leave"});await h.waitEmpty(b);
  assert.equal(await(await h.call(`/test/${b.room}/age`)).json(),null);assert.equal((await h.state(b)).meta,null);
  const gone=await h.rejectedUpgrade(`/ws?room=${b.room}&role=host`,{Authorization:`Bearer ${b.hostToken}`});assert.equal(gone.status,404);
});

test("断线恢复原身份、跨休眠恢复、替换旧连接和主动离开",{timeout:60000},async t=>{
  const h=await harness(t),room=await h.create();
  const host=await h.connect(room,"host",true),guest=await h.connect(room,"guest",true);await host.read();
  guest.ws.close(1000,"模拟客户端取消信令读取");
  const disconnected=await h.waitOffline(room,guest.joined.self);
  assert.equal(disconnected.count,1);assert.equal(disconnected.offline.length,1);
  assert.ok(disconnected.offline[0].expires-Date.now()>115000);
  assert.equal((await h.turn(room,guest.joined.token)).status,401);

  const restored=await h.connect(room,"guest",true,guest,true);
  assert.equal(restored.joined.self,guest.joined.self);assert.equal(restored.joined.token,guest.joined.token);
  assert.deepEqual(restored.joined.peers,[{id:host.joined.self,role:"host"}]);
  const notification=await host.read();assert.equal(notification.type,"join");assert.equal(notification.resumed,true);
  assert.equal(notification.token,undefined);assert.equal(notification.peer.token,undefined);
  assert.equal((await h.state(room)).offline.length,0);
  h.send(host,{type:"offer",to:restored.joined.self,sdp:{type:"offer",sdp:"after resume"}});
  assert.equal((await restored.read()).sdp.sdp,"after resume");
  assert.equal((await h.turn(room,restored.joined.token)).status,200);

  // 旧 socket 尚未报告 close 时也能恢复；迟到 close 不能删除新成员。
  const replaced=await h.connect(room,"guest",true,restored);assert.equal((await host.read()).type,"join");
  await new Promise(resolve=>setTimeout(resolve,50));
  const state=await h.state(room);assert.equal(state.count,2);assert.equal(state.offline.length,0);
  assert.equal((await h.turn(room,replaced.joined.token)).status,429); // 恢复不能重置 TURN 限流。
  h.send(replaced,{type:"answer",to:host.joined.self,sdp:{type:"answer",sdp:"latest socket"}});
  assert.equal((await host.read()).sdp.sdp,"latest socket");
  h.send(replaced,{type:"leave",from:host.joined.self});
  assert.deepEqual(await host.read(),{v:1,type:"leave",from:guest.joined.self,reason:"left"});
  assert.equal((await h.turn(room,guest.joined.token)).status,401);
  const gone=await h.rejectedUpgrade(`/test/${room.room}/join?role=guest&resume=${guest.joined.self}`,{Authorization:`Bearer ${guest.joined.token}`});
  assert.equal(gone.status,401);
});

test("恢复凭证不可伪造或串房、离线占位有上限和到期释放",{timeout:60000},async t=>{
  const h=await harness(t),room=await h.create(),other=await h.create();
  const host=await h.connect(room,"host",true),otherHost=await h.connect(other,"host",true);
  const guests=[];for(let i=0;i<7;i++)guests.push(await h.connect(room,"guest",true));
  for(let i=0;i<7;i++)await host.read();
  const guest=guests[6];guest.ws.close(1001,"临时网络中断");await h.waitOffline(room,guest.joined.self);
  const rejected=async(code,role,id,token)=>await h.rejectedUpgrade(`/test/${code}/join?role=${role}&resume=${id}`,{Authorization:`Bearer ${token}`});
  assert.equal((await rejected(room.room,"guest",guest.joined.self,"wrong")).status,401);
  assert.equal((await rejected(room.room,"host",guest.joined.self,guest.joined.token)).status,401);
  assert.equal((await rejected(room.room,"guest",guest.joined.self,room.hostToken)).status,401);
  assert.equal((await rejected(other.room,"guest",guest.joined.self,guest.joined.token)).status,401);
  assert.equal((await rejected(room.room,"guest","bad",guest.joined.token)).status,400);
  assert.equal((await h.rejectedUpgrade(`/test/${room.room}/join?role=guest`)).status,409);
  assert.equal((await h.state(room)).offline.length,1);

  await(await h.call(`/test/${room.room}/expire`)).text();
  assert.deepEqual(await host.read(),{v:1,type:"leave",from:guest.joined.self,reason:"timeout"});
  assert.equal((await h.state(room)).offline.length,0);
  assert.equal((await rejected(room.room,"guest",guest.joined.self,guest.joined.token)).status,401);
  const newcomer=await h.connect(room,"guest",true);assert.notEqual(newcomer.joined.self,guest.joined.self);

  // 房主和访客同时掉线后，访客可先恢复，仍得到原房主身份。
  otherHost.ws.close(1001,"房主暂时离线");await h.waitOffline(other,otherHost.joined.self);
  const otherGuest=await h.connect(other,"guest",true);
  assert.equal(otherGuest.joined.host,otherHost.joined.self);
  assert.deepEqual(otherGuest.joined.peers,[{id:otherHost.joined.self,role:"host"}]);
  otherGuest.ws.close(1001,"访客也暂时离线");await h.waitOffline(other,otherGuest.joined.self);
  const guestFirst=await h.connect(other,"guest",true,otherGuest,true);
  const hostAfter=await h.connect(other,"host",true,otherHost,true);
  assert.equal(guestFirst.joined.host,hostAfter.joined.self);
  assert.deepEqual(hostAfter.joined.peers,[{id:guestFirst.joined.self,role:"guest"}]);
});

test("VLAN 混合成员、子网迁移、离线租约和恢复快照",{timeout:60000},async t=>{
  const h=await harness(t),room=await h.create();
  const host=await h.connect(room,"host",true,null,false,"&vlan=1&vlanExclude=0");
  assert.equal(host.joined.vlanSubnet,"10.26.1.0/24");assert.equal(host.joined.virtualIp,"10.26.1.2");
  assert.deepEqual(host.joined.vlanPeers,[]);const initial=await host.read();assert.equal(initial.type,"vlan");assert.deepEqual(initial.vlanPeers,[]);
  const legacy=await h.connect(room,"guest",true);
  assert.deepEqual(legacy.joined.peers,[{id:host.joined.self,role:"host"}]);
  assert.equal(legacy.joined.virtualIp,undefined);assert.equal((await host.read()).type,"join");await host.read();
  const guest=await h.connect(room,"guest",true,null,false,"&vlan=1&vlanExclude=1");
  assert.equal(guest.joined.vlanSubnet,"10.26.2.0/24");assert.equal(guest.joined.virtualIp,"10.26.2.3");
  assert.deepEqual(new Map(guest.joined.peers.map(p=>[p.id,p])),new Map([[host.joined.self,{id:host.joined.self,role:"host",virtualIp:"10.26.2.2"}],[legacy.joined.self,{id:legacy.joined.self,role:"guest"}]]));
  const legacyJoin=await legacy.read();assert.deepEqual(legacyJoin.peer,{id:guest.joined.self,role:"guest"});
  assert.equal((await host.read()).peer.virtualIp,"10.26.2.3");
  const moved=await host.read();assert.equal(moved.type,"vlan");assert.equal(moved.virtualIp,"10.26.2.2");
  assert.deepEqual(moved.vlanPeers,[{id:guest.joined.self,role:"guest",virtualIp:"10.26.2.3",active:true}]);
  assert.equal((await guest.read()).type,"vlan");

  guest.ws.close(1001,"offline");await h.waitOffline(room,guest.joined.self);
  const offline=await host.read();assert.equal(offline.type,"vlan");
  assert.deepEqual(offline.vlanPeers,[{id:guest.joined.self,role:"guest",virtualIp:"10.26.2.3",active:false}]);
  assert.ok(!offline.peers.some(p=>p.id===guest.joined.self));
  const next=await h.connect(room,"guest",true,null,false,"&vlan=1&vlanExclude=2");
  assert.equal(next.joined.vlanSubnet,"10.26.3.0/24");assert.equal(next.joined.virtualIp,"10.26.3.4");
  assert.ok(!next.joined.peers.some(p=>p.id===guest.joined.self));
  assert.deepEqual(next.joined.vlanPeers.find(p=>p.id===guest.joined.self),{id:guest.joined.self,role:"guest",virtualIp:"10.26.3.3",active:false});
  await host.read();const migration=await host.read();assert.equal(migration.vlanPeers.find(p=>p.id===guest.joined.self).virtualIp,"10.26.3.3");
  await legacy.read();await next.read();
  const restored=await h.connect(room,"guest",true,guest,true);
  assert.equal(restored.joined.virtualIp,"10.26.3.3");
  await host.read();assert.equal((await host.read()).vlanPeers.find(p=>p.id===guest.joined.self).active,true);
  await next.read();await next.read();await legacy.read();await restored.read();
  h.send(restored,{type:"leave"});assert.equal((await host.read()).type,"leave");
  assert.ok(!(await host.read()).vlanPeers.some(p=>p.id===guest.joined.self));
  await next.read();await next.read();await legacy.read();
  next.ws.close(1001,"offline");await h.waitOffline(room,next.joined.self);await host.read();
  await(await h.call(`/test/${room.room}/expire`)).text();
  assert.equal((await host.read()).reason,"timeout");assert.deepEqual((await host.read()).vlanPeers,[]);
});

test("VLAN 参数有界、无可用子网时拒绝且不破坏恢复会话",{timeout:60000},async t=>{
  const h=await harness(t),room=await h.create();
  const host=await h.connect(room,"host",true,null,false,"&vlan=1");await host.read();
  const base=`/test/${room.room}/join?role=guest`;
  for(const suffix of ["&vlan=0","&vlan=1&vlan=1","&vlanExclude=1","&vlan=1&vlanExclude=1,2","&vlan=1&vlanExclude=256","&vlan=1&vlanExclude=-1","&vlan=1&vlanExclude=01","&vlan=1"+"&vlanExclude=0".repeat(257)]) {
    assert.equal((await h.rejectedUpgrade(base+suffix)).status,400);
  }
  const all=Array.from({length:256},(_,i)=>`&vlanExclude=${i}`).join("");
  assert.equal((await h.rejectedUpgrade(base+"&vlan=1"+all)).status,409);
  const resume=`/test/${room.room}/join?role=host&resume=${host.joined.self}&vlan=1`+all;
  assert.equal((await h.rejectedUpgrade(resume,{Authorization:`Bearer ${host.joined.token}`})).status,409);
  assert.equal((await h.state(room)).count,1);
  const guest=await h.connect(room,"guest",true,null,false,"&vlan=1&vlanExclude=0&vlanExclude=1");
  assert.equal(guest.joined.vlanSubnet,"10.26.2.0/24");
  assert.equal((await host.read()).type,"join");assert.equal((await host.read()).type,"vlan");
});

test("恢复时重新声明排除规则并释放到期的 VLAN 地址",{timeout:60000},async t=>{
  const h=await harness(t),room=await h.create();
  const host=await h.connect(room,"host",true,null,false,"&vlan=1&vlanExclude=0");await host.read();
  const guest=await h.connect(room,"guest",true,null,false,"&vlan=1&vlanExclude=1");
  await host.read();await host.read();await guest.read();
  guest.ws.close(1001,"offline");await h.waitOffline(room,guest.joined.self);await host.read();
  const restored=await h.connect(room,"guest",true,guest,true,"&vlan=1&vlanExclude=2");
  assert.equal(restored.joined.virtualIp,"10.26.1.3");
  await host.read();assert.equal((await host.read()).vlanSubnet,"10.26.1.0/24");await restored.read();
  restored.ws.close(1001,"offline again");await h.waitOffline(room,restored.joined.self);await host.read();
  await(await h.call(`/test/${room.room}/expire`)).text();await host.read();await host.read();
  const newcomer=await h.connect(room,"guest",true,null,false,"&vlan=1&vlanExclude=1");
  assert.equal(newcomer.joined.vlanSubnet,"10.26.2.0/24");
  assert.equal(newcomer.joined.virtualIp,"10.26.2.3");
});
