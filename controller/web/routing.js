// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const routingPages = {status:"运行状态", groups:"上游服务器组", forwards:"条件转发", bootstrap:"引导 DNS"};
let routingView = "status", routingFocus, routingController, routingPending;
try {
  const saved = desk.prefs.getItem("dns.routing.view");
  if (Object.hasOwn(routingPages,saved)) routingView = saved;
} catch {}

function routingMembers() {
  return managementGroups.find(g => g.key === managementKey)?.members || [];
}

function routingFromOverview(item) {
  let scope;
  if (item) {
    const members = Object.keys(item.states);
    const group = managementGroups.find(g => g.key === managementKey && g.members.some(n => members.includes(n)))
      || managementGroups.find(g => g.members.some(n => members.includes(n)));
    if (!group) return notice("未找到该上游所属的管理对象，请刷新总览");
    scope = group.key;
  }
  workspace.jump({page:"routing",tab:"status",scope,focus:item,window_ms:trend?.window_ms});
}

function routingTab(tab, focus) {
  if (page !== "routing" || !Object.hasOwn(routingPages,tab)) return;
  if ($("dialog[open]")) return notice("请先关闭当前窗口");
  const changed = routingView !== tab;
  routingView = tab;
  routingFocus = focus;
  try { desk.prefs.setItem("dns.routing.view", tab); } catch {}
  if (changed) interactions.renderTab(".routing-content");
  else render();
}

function routing() {
  routingController?.abort();
  const controller = routingController = new AbortController();
  const {signal} = controller;
  pageController.signal.addEventListener("abort", () => controller.abort(), {once:true, signal});
  const nav = el("nav", undefined, "routing-nav ui-tabs");
  nav.setAttribute("aria-label","上游与转发");
  for (const [key,label] of Object.entries(routingPages)) {
    const opt = button(label, () => routingTab(key), "plain");
    if (key === routingView) opt.setAttribute("aria-current","page");
    nav.append(opt);
  }
  const container = el("div",undefined,"routing-content");
  $("#content").append(nav,container);
  const focus = routingFocus;
  routingFocus = undefined;
  if (state?.queryError) {
    const box = panel("无法读取上游配置");
    box.append(el("p",state.queryError,"help"));
    container.append(box);
    if (routingView !== "status") return;
  }
  if (routingView !== "status") routingConfig(routingView,container,signal,focus);
  if (["status","bootstrap"].includes(routingView)) routingStatus(routingView,container,signal,focus);
}

// 节点运行操作始终使用选中的后端，不跟随主节点转移。
function routingRuntime(node, payload, signal) {
  const {action, ...data} = payload;
  if (!["stats","test","refresh"].includes(action)) throw Error("不支持的节点操作");
  if (action !== "stats") {
    if (!editable()) throw Error("该操作需要管理员权限");
    data.id = newID();
  }
  return nodeAPI("/api/routing/"+action, {method:"POST",body:JSON.stringify(data),signal}, node);
}

// 预览、确认和回执核对始终使用同一登录会话、管理对象、业务版本和页面实例。
function routingContext() {
  const key = managementKey, node = current, original = state, account = user;
  const signal = routingController.signal;
  function check() {
    if (signal.aborted || page !== "routing" || state !== original || current !== node ||
        user !== account || key !== managementKey || !routingMembers().includes(node))
      throw Error("当前管理对象或配置已变化，请重新打开并预览");
  }
  async function call(action, payload,requestSignal=signal) {
    check();
    const data = await nodeAPI("/api/routing/"+action,{
      method:"POST",body:JSON.stringify(payload),signal:requestSignal,
    },node);
    check();
    return data;
  }
  return {signal, call, check, expected:original.revision};
}

function routingMatch(config, fields) {
  const ctx = routingContext();
  return ctx.call("query",{mode:"match",expected:ctx.expected,config,...fields});
}

function routingValue(kind, value) {
  if (kind==="allowed_cidrs") return value?.length ? value.join("\n") : "允许所有来源";
  if (!value) return "—";
  if (kind === "bootstrap_dns") return value.join("\n");
  if (kind === "forward") return [value.suffix, value.view || "所有视图", "→ "+value.group,
    value.disabled?"停用":"启用",value.view_first?"本视图优先":"",value.remark].filter(Boolean).join(" · ");
  const tier = (key, label) => (value[key]||[]).map(address =>
    label+(value["disabled_"+key]?.includes(address)?"（停用）":"")+"  "+address);
  const backup = value.fallback_servers?.some(a => !value.disabled_fallback_servers?.includes(a));
  return [value.name+(value.disabled?" · 停用":""),...tier("servers","首选"),...tier("fallback_servers","备用"),
    "首选单次 "+(value.server_timeout || (backup?"1s":"跟随总超时")),
    backup && "首选阶段 "+(value.primary_timeout||"2s")+" · 备用单次 "+(value.fallback_server_timeout||"300ms"),
    value.remark].filter(Boolean).join("\n");
}

function routingConfirm(preview,options,ctx) {
  return new Promise(resolve => {
    const parent=motion.top();
    const dialog = recordModal(options.title||"确认上游配置变更",true,"wide");
    if(options.importing)DNSImport.changes(dialog,parent,preview.changes.filter(x=>x.kind==="forward"));
    const guard = new AbortController();
    const {changes,warnings} = preview;
    const body = el("div",undefined,"routing-diff");
    body.append(el("p","共 "+changes.length+" 项变更 · "+(preview.dns_changed?"将更新解析版本":"解析版本保持不变"),"help"));
    if(options.remove)body.append(el("p",routingRemoval(options)+" 受审计保留期限制。","help"));
    if (options.outside) body.append(el("p","包含当前筛选结果之外的 "+options.outside+" 条规则","routing-caution"));
    for (const warning of warnings||[]) body.append(el("p",warning,"routing-caution"));
    const kinds = {allowed_cidrs:"来源网段",forward:"条件转发",group:"上游组",bootstrap_dns:"引导 DNS"};
    let start = 0;
    const list = el("div");
    const more = button("查看更多",appendRows,"plain");
    function appendRows() {
      const chunk = changes.slice(start,start+25);
      for (const {kind,before,after} of chunk) {
        const row = el("section");
        row.append(el("strong",(!before?"新增":!after?"删除":"修改")+" · "+kinds[kind]));
        for (const [title,v] of [["变更前",before],["变更后",after]]) {
          const item = el("div");
          item.append(el("small",title),el("span",routingValue(kind,v)));
          row.append(item);
        }
        list.append(row);
      }
      start+=chunk.length;
      more.hidden = start>=changes.length;
    }
    appendRows();
    body.append(list,more);
    let accepted = false;
    const accept = () => {accepted = true;dialog.close();};
    const verb=options.verb||"保存上游配置";
    const apply = options.hold || preview.high_risk ? recordHoldButton("长按 3 秒"+verb+(options.hold?" · "+preview.changes.length+" 项":""), accept, guard.signal, options.hold?"需要长按3秒执行批量命令":"") :
      button("确认"+verb,accept);
    apply.classList.add(options.remove?"danger":"primary");
    const actions = el("div",undefined,"dialog-actions");
    actions.append(button("取消",()=>dialog.close()),apply);
    dialog.append(body,actions);
    ctx.signal.addEventListener("abort",()=>dialog.close(),{signal:guard.signal,once:true});
    dialog.addEventListener("close",()=>{guard.abort();resolve(accepted);},{once:true});
  });
}

async function routingSave(config, options={}) {
  requireBusinessWrite();
  const ctx = routingContext();
  if (routingPending && !routingPending.aborted) throw Error("请等待当前配置操作完成");
  routingPending = ctx.signal;
  const parent = motion.top();
  const initiator = parent?.querySelector("#edit-fields > *") || parent?.firstElementChild;
  const command = {id:newID(),expected:ctx.expected,...(options.recovery||{config:structuredClone(config)})};
  try {
    const preview = await collaboration.preview(ctx.call,command,ctx.signal,state);
    if (motion.top() !== parent || (parent && !initiator?.isConnected)) return false;
    if (!preview.changes?.length) { if(!DNSImport.noChange(parent))notice("配置没有变化");return false; }
    if (!await routingConfirm(preview,options,ctx)) return false;
    ctx.check();
    requireBusinessWrite();
    const result = await submitRecordCommand({...command,token:preview.token},preview,ctx.signal,
      ctx.call, (mode,fields)=>ctx.call("query",{mode,...fields}));
    ctx.check();
    if (parent && motion.top() === parent && initiator?.isConnected) {
      parent.close();
      ui.closeDrawers();
    }
    notice(options.remove?routingRemoval(options):"上游配置已保存 · 业务版本 "+result.revision,true);
    await listMotion.commit(preview.changes,{kind:routingView==="groups"?"group":"forward"});
    if(options.remove)recoveryUI.offer("routing",()=>routingDeleted(options.verb==="删除上游组"?"group":"forward"));
    return true;
  } catch (err) {
    if(options.importing)throw err;
    if (!ctx.signal.aborted) notice(err.status===409 ? "配置已变化或存在冲突，请核对后重新预览。"+err.message : err.message);
    return false;
  } finally {
    if (routingPending===ctx.signal) routingPending=undefined;
  }
}

function routingRemoval(options){
  return options.verb==="删除上游组"?"删除后可在【上游服务器组 → 已删除上游组】找回。":"删除后可在【条件转发 → 更多 → 已删除规则】找回。";
}
function routingDeleted(kind){
  const ctx=routingContext(),group=kind==="group",rows=group?state.groups:state.forwards;
  recoveryUI.history({
    title:group?"已删除上游组":"已删除规则 · 条件转发",
    read:(mode,page,signal)=>ctx.call("query",{mode,kind,page,expected:ctx.expected},signal),
    current:id=>rows.find(x=>x.id===id),describe:v=>routingValue(kind,v),
    openHistory:r=>routingHistory(kind,rows.indexOf(r)),
    restore:v=>routingSave(null,{hold:true,verb:group?"恢复上游组":"恢复条件转发",recovery:{kind,target:v.id,event:v.event}})
  });
}
async function routingHistory(kind,index) {
  const ctx = routingContext();
  const key = {group:"groups",forward:"forwards",bootstrap:"bootstrap_dns"}[kind];
  const target = kind==="bootstrap" ? key : state[key][index].id;
  const dialog = recordModal("变更历史");
  const body = el("div",undefined,"routing-history");
  dialog.append(body);
  zonePage.historyPager(body,(page,signal)=>ctx.call("query",{
    mode:"history",expected:ctx.expected,kind:kind==="bootstrap"?key:kind,target,page
  },signal),(body,info)=>{
    if (!info.items.length) body.append(el("p","没有可用的历史记录","help"));
    for (const event of info.items) {
      const row=el("section");
      row.append(el("strong",recordTime(event.time)+" · "+event.actor+" · 版本 "+event.revision));
      for (const [label,value] of [["变更前",event.before],["变更后",event.after]]) {
        if (!value) continue;
        const line=el("div");
        line.append(el("small",label),el("span",routingValue(kind==="bootstrap"?key:kind,value)));
        if (businessEditable()) line.append(button("恢复此版本",async()=>{
          ctx.check();
          const config=structuredClone({groups:state.groups,forwards:state.forwards,bootstrap_dns:state.bootstrap_dns});
          if(kind==="bootstrap") config[key]=value;
          else {
            const entry=config[key][index];
            if (kind==="group") for(const f of config.forwards) if (f.group===entry.name) f.group=value.name;
            config[key][index]={...value,id:entry.id};
          }
          if(await routingSave(config,{hold:true,verb:"恢复上游配置"})) dialog.close();
        }));
        row.append(line);
      }
      body.append(row);
    }
  });
}
