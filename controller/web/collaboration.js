// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 只有单项编辑可以重算草稿。批量操作、排序和导入必须重新核对完整范围。
const collaboration=(()=>{
 const labels={name:"名称",view:"视图",owner:"负责人",project:"项目",remark:"备注",disabled:"停用",priority:"优先级",cidrs:"网段",category:"分类",source:"来源",source_id:"来源编号",other_sources:"其他来源",action:"动作",value:"值",suffix:"匹配域名",group:"目标组",view_first:"视图优先",ttl:"TTL",expires_at:"到期时间",soa:"SOA",ns:"NS",types:"记录类型",match:"匹配方式",cidr:"来源网段",servers:"首选上游",fallback_servers:"备用上游",disabled_servers:"停用地址",disabled_fallback_servers:"停用备用",every:"间隔",unit:"周期",enabled:"启用",at:"时间",keep:"自动保留",pre_keep:"恢复前保留",manual_days:"手动期限",auto_days:"自动期限",weekdays:"星期",month_day:"执行日",retry_count:"重试次数",retry_minutes:"重试间隔",catch_up:"补备份",bootstrap_dns:"引导 DNS"};
 function same(a,b){
  if(a&&b&&typeof a==="object"&&typeof b==="object"){
   const keys=new Set([...Object.keys(a),...Object.keys(b)]);
   return Array.isArray(a)===Array.isArray(b)&&[...keys].every(k=>same(a[k],b[k]));
  }
  return a===b||[a,b].every(v=>v==null||v===""||v===false||v===0||Array.isArray(v)&&!v.length);
 }
 function choose(before,latest,draft,keys,signal){
  return new Promise((resolve,reject)=>{
   const {d,body}=workspace.dialog("核对其他管理员的修改","","wide");
   const controls=new Map(),rows=[];
   const show=x=>typeof x==="boolean"?x?"是":"否":typeof x==="object"?JSON.stringify(x):String(x??"—");
   for(const k of keys){
    const server=!same(before[k],latest[k]),mine=!same(before[k],draft[k]);
    if(!server&&!mine)continue;
    const select=el("select"),conflict=server&&mine&&!same(latest[k],draft[k]);
    if(conflict)select.add(new Option("请选择",""));
    select.add(new Option("服务器最新","server"));select.add(new Option("我的修改","mine"));
    select.value=conflict?"":mine?"mine":"server";
    select.setAttribute("aria-label",(labels[k]||k)+"采用");
    controls.set(k,select);
    rows.push([labels[k]||k,...[before,latest,draft].map(o=>show(o[k])),select]);
   }
   const grid=table(["字段","编辑前","服务器最新","我的修改","采用"],rows);grid.classList.add("record-merge-table");
   const buttons=el("div",undefined,"dialog-actions");
   buttons.append(button("返回编辑",()=>d.close()),button("合并并重新校验",()=>{
    const out={...draft};
    for(const [k,select] of controls){
     if(!select.value){select.focus();throw Error("请先选择冲突字段")}
     if(select.value==="server"){if(latest[k]===undefined)delete out[k];else out[k]=latest[k]}
    }
    resolve(out);d.close();
   },"primary"));
   body.append(el("p","配置已更新。请逐项选择有冲突的值，合并后仍须重新确认。","help"),grid,buttons);
   ui.drawerDraft(d);
   d.addEventListener("close",()=>reject(new DOMException("已保留原草稿","AbortError")),{once:true});
   signal?.addEventListener("abort",()=>d.close(),{once:true});
  })
 }
 async function preview(call,cmd,signal,original){
  try{return await call("preview",cmd,signal)}catch(e){
   if(e.status!==409||!$("#editor").open||signal?.aborted||!original||cmd.action&&cmd.action!=="save")throw e;
   const account=user,group=managementKey,place=page,form=$("#edit-fields").firstElementChild;
   const valid=()=>user===account&&group===managementKey&&place===page&&form?.isConnected&&$("#editor").open&&!signal?.aborted;
   const reload=async()=>{
    if(cmd.rule){
     const d=await workspace.detail("blocks",cmd.rule.id,signal);
     return {revision:d.revision,blocks:[d.object]}
    }
    return nodeAPI("/api/"+place+"/query",{method:"POST",body:"{}",signal});
   };
   if(cmd.rule&&!cmd.rule.id)throw e;
   const data=await reload();
   if(!valid()||!data.revision||data.revision===cmd.expected)throw e;
   let next={...cmd,id:newID(),expected:data.revision};
   if(cmd.config){
    const cfg={};
    for(const field of ["groups","forwards","bootstrap_dns"]){
     const before=original[field]||[],latest=data[field]||[],changed=cmd.config[field]||[];
     if(same(before,changed)){cfg[field]=latest;continue}
     if(same(before,latest)){cfg[field]=changed;continue}
     if(field==="bootstrap_dns"){cfg[field]=(await choose({[field]:before},{[field]:latest},{[field]:changed},[field],signal))[field];continue}
     if(!same(before.map(v=>v.id),changed.map(v=>v.id)))throw Error("列表结构和服务器数据均已变化，请重新核对顺序");
     cfg[field]=structuredClone(latest);
     for(const [i,x] of changed.entries()){
      if(same(x,before[i]))continue;
      const n=latest.findIndex(y=>y.id===x.id);
      if(!x.id||n<0)throw Error("原配置已被移除，已保留编辑内容");
      cfg[field][n]=await choose(before[i],latest[n],x,[...new Set([...Object.keys(before[i]),...Object.keys(x),...Object.keys(latest[n])])].filter(k=>!["id","created_by","created_at","updated_at"].includes(k)),signal);
     }
    }
    next.config=cfg;
   }else{
    const prop=cmd.rule?"rule":cmd.zones?"zones":cmd.views?"views":"rules";
    const rows=cmd.rule?[cmd.rule]:cmd[prop];
    if(rows?.length!==1||!rows[0].id)throw e;
    const item=rows[0],key=cmd.rule?"blocks":prop==="rules"&&cmd.kind==="source"?"sources":prop;
    const latest=data[key]?.find(x=>x.id===item.id),before=cmd.rule?original:original[key]?.find(x=>x.id===item.id);
    if(!before||!latest)throw Error("对象已被其他管理员删除或迁移，已保留编辑内容");
    const keys=Object.keys(item).filter(k=>k!=="id");
    if(prop==="rules")for(const k of ["value","ttl","addresses","other","types"])if(!keys.includes(k))keys.push(k);
    const merged=await choose(before,latest,item,keys,signal);
    next[prop]=cmd.rule?merged:[merged]
   }
   if(!valid())throw Error("页面或管理对象已变化");
   Object.assign(cmd,next);
   return await call("preview",cmd,signal);
  }
 }
 return {preview,choose};
})();
