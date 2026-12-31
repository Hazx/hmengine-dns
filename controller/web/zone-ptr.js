// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

// 地址输入只用于提示。提交时后端按当前业务版本重新查找区域并检查冲突。
function recordPTRControl(grid,options,copy,type,address,view,hostname) {
  const wrapper=el("div",undefined,"full ptr-control");
  const linked=!copy&&options.linked_ptr;
  const label=el("label"),toggle=el("input",undefined,"record-selection");
  toggle.type="checkbox";toggle.name="sync_reverse";
  label.append(toggle,linked?"同时更新关联的 PTR 反向解析记录":"同时创建 PTR 反向解析记录");
  const help=el("span",undefined,"help");
  const network=field("创建匹配的反向区域 / CIDR","ptr_network");
  const input=$("input",network);
  wrapper.append(label,help,network);grid.append(wrapper);
  function reverse(raw) {
    const text=raw.trim();
    if(type.value==="A"&&/^\d+\.\d+\.\d+\.\d+$/.test(text)){
      const parts=text.split(".");
      if(parts.every(x=>Number(x)<=255))return parts.reverse().join(".")+".in-addr.arpa.";
    }
    if(type.value==="AAAA"&&text.includes(":")){
      try{
        const ip=new URL("http://["+text+"]/").hostname.slice(1,-1);
        const [left,right]=ip.split("::");
        const a=left?left.split(":"):[],b=right?right.split(":"):[];
        return [...a,...Array(8-a.length-b.length).fill("0"),...b].map(v=>v.padStart(4,"0")).join("").split("").reverse().join(".")+".ip6.arpa.";
      }catch{}
    }
    return "";
  }
  let previous;
  function update(){
    const enabled=["A","AAAA"].includes(type.value)&&!hostname.value.includes("*");
    const key=JSON.stringify([enabled,type.value,address.value,view.value,enabled&&toggle.checked]);
    if(previous===key)return;
    previous=key;
    wrapper.hidden=!enabled&&!linked;
    toggle.disabled=!enabled;
    if(!enabled)toggle.checked=false;
    const owner=reverse(address.value);
    const match=(options.reverse_zones||[]).filter(z=>(!z.view||z.view===view.value)&&(owner===z.name||owner.endsWith("."+z.name)))
      .sort((a,b)=>b.name.length-a.name.length||Number(!!b.view)-Number(!!a.view))[0];
    network.hidden=input.disabled=!enabled||!toggle.checked||!!match||!owner;
    input.required=!input.disabled;
    input.placeholder=type.value==="A"?"例如 192.168.10.0/24":"例如 2001:db8::/64";
    ui.hint(help,(linked?"当前关联 "+linked.name+"。更改地址或名称后如不勾选，将保留原 PTR 并解除关联。":"")+
      (!enabled?"":match?"匹配 "+match.name+" · "+(match.view||"所有视图"):owner?"未匹配反向区域，勾选后可同时创建。":"填写有效的 IP 地址后自动匹配反向区域。"));
  }
  for(const control of [type,address,view,hostname,toggle]){
    for(const evt of ["input","change"])control.addEventListener(evt,update);
  }
  address.addEventListener("bindingchange",update);
  update();
  return ()=>toggle.checked&&!toggle.disabled?{ptr_mode:"sync",ptr_network:input.disabled?"":input.value.trim()}:{};
}
