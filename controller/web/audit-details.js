// Copyright (c) 2026-2027 Hazx
// SPDX-License-Identifier: AGPL-3.0-only

"use strict";

const auditDetails=(()=>{
  const labels={record:"域名记录",common_record:"常用记录",block:"域名屏蔽",group:"上游组",forward:"条件转发",bootstrap_dns:"引导 DNS",view:"解析视图",zone:"解析区域",policy:"域名策略",source_rule:"来源规则",source_default:"来源默认动作",recycle_bin:"域名回收站",common_recycle_bin:"常用记录回收站",block_recycle_bin:"屏蔽回收站",node:"节点状态",schedule:"备份设置",block_category:"屏蔽分类",block_source:"屏蔽来源",block_batch:"屏蔽批次"};
  const fields={rrset:"记录集设置",name:"名称",id:"对象 ID",type:"类型",ttl:"TTL（秒）",view:"视图",value:"记录值",force_resolve:"强制解析",owner:"负责人",project:"项目",remark:"备注",created_at:"创建时间",updated_at:"修改时间",expires_at:"到期时间",disabled:"停用",enabled:"启用",deleted_at:"删除时间",deleted_by:"删除人",created_by:"创建人",common_record_id:"关联常用记录 ID",reverse_of:"反向关联 ID",category:"分类",source:"来源",cidr:"来源网段",cidrs:"网段",action:"动作",priority:"优先级",addresses:"地址",match:"匹配方式",group:"上游组",servers:"首选上游",fallback_servers:"备用上游",suffix:"后缀",at:"执行时间",every:"执行间隔",keep:"留存份数",unit:"时间单位",retry_count:"重试次数",retry_minutes:"重试间隔（分钟）",catch_up:"补备份",data:"内容",generation:"规则代次"};
  const ops={create:"新增",edit:"修改",delete:"删除"};
  function format(v,k){
    if(v==null||v==="")return "—";
    if(typeof v==="boolean")return v?"是":"否";
    if(typeof v==="number"&&k.endsWith("_at"))return nodeTime(v);
    return typeof v==="object"?JSON.stringify(v,null,2):String(v);
  }
  const obj=v=>v==null?{}:typeof v==="object"&&!Array.isArray(v)?v:{data:v};
  function diff(before,after,all=false,names=["修改前","修改后"]){
    const left=obj(before),right=obj(after),rows=[];
    for(const k of new Set([...Object.keys(left),...Object.keys(right)])){
      const changed=JSON.stringify(left[k])!==JSON.stringify(right[k]);
      if(!all&&!changed)continue;
      const cell=(value,cls)=>{
        const box=el("div",undefined,"au-value"+(changed&&value!=null?" "+cls:"")),text=el("span",format(value,k));
        box.append(text);if(value!=null)box.append(nodeLink("复制",()=>copyNodeField(text)));return box;
      };
      const pair=[fields[k]||k];
      if(names.length>1)pair.push(cell(left[k],"au-before"));
      pair.push(cell(right[k],"au-after"));
      rows.push(pair);
    }
    if(!rows.length)return el("p","未发现不同字段","help");
    const box=table(["字段",...names],rows);box.classList.add("au-diff");return box;
  }
  function open(row,api){
    const d=recordModal("操作审计详情",false,"wide"),tabs=el("div",undefined,"record-tabs zone-tabs ui-segments"),body=el("div",undefined,"au-body");
    const lifetime=new AbortController(),selected=new Map();
    d.addEventListener("close",()=>{clearTimeout(timer);request?.abort();lifetime.abort();panes.clear();},{once:true});
    d.append(el("p",api.title(row)+" · "+(row.object||row.node||row.id),"zone-subtitle"),tabs,body);
    let section,seq=0,request,originalRevision,timer;
    const panes=new Map();
    const buttons=["基本信息","变更详情","影响范围","原始数据"].map((label,i)=>button(label,()=>select(i)));
    tabs.append(...buttons);
    const call=(mode,values,signal)=>api.call(mode,{...values,key:row.key},signal);
    const act=()=>d.open&&body.isConnected&&!lifetime.signal.aborted;
    // 每个页签只保留本次查看的内容，搜索、页码、对比模式和展开项互相独立。
    function select(i){
      if(section===i)return;
      const previous=panes.get(section);
      if(previous){
        clearTimeout(timer);request?.abort();
        previous.top=d.scrollTop;previous.restore=ui.rememberPane(body);
        previous.content.replaceChildren(...body.childNodes);
      }
      section=i;
      buttons.forEach((b,k)=>b.setAttribute("aria-current",i===k?"page":"false"));
      const existing=panes.get(i);
      if(existing){
        body.append(existing.content);
        d.scrollTop=existing.top;existing.restore();
        existing.resume?.();
        return;
      }
      d.scrollTop=0;
      const pane={content:document.createDocumentFragment()};
      panes.set(i,pane);
      if(i===0){
        const copies=(row.copies||[]).map(c=>c.name+" · "+(c.pending?"等待转存":"已归档"));
        if(row.conflict)copies.push("审计内容或回执冲突，需分别核对节点");
        else if(row.partial)copies.push("当前仅有部分节点证据，请检查同步、连接和保留范围");
        const id=el("span",row.id),line=el("div",undefined,"au-value");line.append(id,nodeLink("复制",()=>copyNodeField(id)));
        body.append(detailFacts([["操作时间",api.time(row)],["操作人",row.actor],["操作分类",api.categories[row.category]],["执行结果",api.result(row)],["风险等级",api.risk(row)],["执行节点",row.node],["操作来源",api.sources[row.source]],["来源 IP",editable()?row.ip:"仅管理员可见"],["操作耗时",row.duration==null?"—":row.duration+" ms"],["影响数量",api.count(row)||"—"],["业务版本",row.revision||"—"],["解析版本",row.dns??"—"],["操作 ID",line,true],["关联操作",row.related?nodeLink(row.related,()=>auditPage.go("",row.related,false,api.group)):"—",true],["保存情况",copies.join("\n")||(row.legacy?"旧版摘要":"当前控制器已记录"),true]]));
        const note=el("div",undefined,"help");body.append(note);
        if(row.legacy)note.textContent="旧版节点只提供摘要。";
        else{
          const readNote=async()=>{
            request?.abort();
            const handle=request=new AbortController();
            try{
              const {detail}=await call("detail",{page:1,size:1},handle.signal);
              if(!act()||handle.signal.aborted||section!==i)return;
              note.textContent=[detail.note,detail.result&&detail.result!==row.result?detail.result:""].filter(Boolean).join(" · ");
              pane.resume=null;
            }catch(e){
              if(act()&&!handle.signal.aborted&&section===i)ui.detailError(note,e.message,readNote);
            }
          };
          pane.resume=readNote;readNote();
        }
        return;
      }
      if(row.legacy){body.append(el("p","旧版节点仅提供摘要。","help"));return;}
      let showAll=false,compare=false,term="",kind="",op="";
      const list={key:"audit-changes",prefix:"hmengine-dns.audit.items.",page:1,size:readRecordPageSize("hmengine-dns.audit.items.")};
      const bar=el("div",undefined,"au-tools"),area=el("div",undefined,"au-changes"),foot=el("div");
      const pager=recordPager(load,list);
      pager.element.setAttribute("aria-label","变更明细分页");
      const error=el("div",undefined,"list-read-error");
      const hold=()=>{
        clearTimeout(timer);request?.abort();
        area.inert=foot.inert=true;pager.busy(true);area.setAttribute("aria-busy","true");
      };
      const refresh=()=>{list.page=1;load();};
      const search=searchBox("搜索域名、IP 或变更内容","",v=>{term=v;list.page=1;hold();timer=setTimeout(load,240);});
      function filter(label,dict,change){
        const sel=el("select");sel.add(new Option(label,""));sel.setAttribute("aria-label",label);
        for(const [value,title] of Object.entries(dict))sel.add(new Option(title,value));
        sel.onchange=()=>{change(sel.value);refresh();};return sel;
      }
      if(i!==3)bar.append(search,filter("全部动作",ops,x=>op=x),filter("全部对象",labels,x=>kind=x));
      if(i===1){
        const a=button("显示全部字段",()=>{showAll=!showAll;a.textContent=showAll?"仅显示变更字段":"显示全部字段";load();});
        const b=button("对比当前配置",()=>{compare=!compare;b.textContent=compare?"返回历史对比":"对比当前配置";load();});
        bar.append(a,b);
      }
      if(i===2)body.append(el("p","新增 "+(row.added||0)+" 条　修改 "+(row.changed||0)+" 条　删除 "+(row.removed||0)+" 条　关联影响 "+(row.affected||0)+" 条","au-counts"));
      body.append(bar,error,area,pager.element,foot);
      const update=()=>{
        foot.replaceChildren();
        foot.hidden=!editable()||i===3||!selected.size;
        foot.className=foot.hidden?"":"au-tools drawer-footer";
        if(foot.hidden)return;
        foot.append(el("span","已选 "+selected.size+" 项","help"));
        for(const before of [true,false]){
          const b=button(before?"恢复到操作前":"恢复到操作后",()=>restore([...selected.values()],before));
          b.disabled=[...selected.values()].some(x=>!(before?x.can_before:x.can_after));foot.append(b);
        }
        foot.append(button("取消选择",()=>{selected.clear();load();},"plain"));
      };
      async function load(){
        if(!act()||section!==i)return;
        hold();
        const serial=++seq;request=new AbortController();
        const handle=request;
        const initial=!area.firstChild||!!area.querySelector(".detail-retry,.detail-pending");
        if(initial){ui.detailLoading(area);pager.element.hidden=true;}
        try{
          const res=await call("detail",{page:list.page,size:list.size,search:term,kind,change:op},handle.signal);
          if(handle.signal.aborted||!act()||serial!==seq||section!==i)return;
          const detail=res.detail,items=detail.changes||[];
          const pages=Math.max(1,Math.ceil(detail.total/list.size));
          if(list.page>pages){list.page=pages;return load();}
          if(originalRevision!=null&&detail.revision!==originalRevision){selected.clear();notice("当前业务版本已变化，请重新核对恢复项。");}
          originalRevision=detail.revision;
          // 同一操作里的 index 是原变更序号。只复用仍在当前结果中的展开状态。
          const expanded=new Map([...area.querySelectorAll("details[data-index]")].map(x=>[x.dataset.index,x.open]));
          const content=document.createDocumentFragment();
          if(detail.note){
            if(!items.some(x=>x.can_before||x.can_after))selected.clear();
            content.append(el("p",detail.note,"help"));
          }
          if(i===3){
            const pre=el("pre",JSON.stringify({event:row,detail},null,2));
            const actions=el("div",undefined,"au-tools");
            actions.append(button("复制本页",()=>copyNodeField(pre)));
            if(editable())actions.append(button("导出本条审计",()=>api.exportOne()));
            content.append(actions,pre);
          }else if(!items.length&&!detail.note)content.append(el("div","没有符合条件的字段变更","empty"));
          else for(const x of items){
            const item=el("details",undefined,"au-change"),heading=el("summary");
            const check=el("input",undefined,"record-selection");check.type="checkbox";check.checked=selected.has(x.index);
            check.setAttribute("aria-label","选择 "+x.object);
            check.onclick=e=>e.stopPropagation();
            check.onchange=()=>{if(check.checked)selected.set(x.index,x);else selected.delete(x.index);update();};
            if(x.can_before||x.can_after)heading.append(check);
            heading.append(nodeFlag(ops[x.op],x.op==="delete"?"bad":x.op==="create"?"good":"normal"),el("span",labels[x.kind]||x.kind),el("strong",x.object||x.id));
            item.append(heading);content.append(item);
            const build=()=>{
              if(item.children.length>1)return;
              if(compare&&i===1){
                item.append(diff(x.after,x.current,showAll,["操作后","当前配置"]));
                if(x.before!=null)item.append(diff(x.before,x.current,showAll,["操作前","当前配置"]));
              }else item.append(diff(x.before,x.after,i===2||showAll));
              const controls=el("div",undefined,"au-tools");
              const kind=({record:"records",common_record:"common_records",block:"blocks",zone:"zones",view:"views",source_rule:"source_rules",policy:"policies",group:"groups",forward:"forwards"})[x.kind];
              if(kind&&x.id&&x.current!=null)controls.append(button("定位当前对象",()=>workspace.jump({scope:api.group,kind,id:x.id,title:x.current.name||x.object,page:kind==="source_rules"?"policies":["groups","forwards"].includes(kind)?"routing":kind})));
              if(x.current!=null)controls.append(button("查看当前配置",()=>{
                const current=recordModal("当前配置",true);current.append(diff(null,x.current,true,["当前配置"]));
              }));
              if(x.can_before)controls.append(button("恢复到操作前",()=>restore([x],true)));
              if(x.can_after)controls.append(button("恢复到操作后",()=>restore([x],false)));
              if(controls.childElementCount)item.append(controls);
            };
            item.ontoggle=()=>{if(item.open)build();};
            item.dataset.index=String(x.index);
            if(expanded.get(item.dataset.index)??(items.length===1||i===1&&items.length<=3)){item.open=true;build();}
          }
          error.replaceChildren();area.replaceChildren(content);area.removeAttribute("aria-busy");
          area.inert=foot.inert=false;
          pager.element.hidden=pager.element.hidden&&detail.total<=list.size&&list.page===1&&list.size===25;
          pager.update(pages);update();
        }catch(e){
          if(handle.signal.aborted||!act()||serial!==seq||section!==i)return;
          area.removeAttribute("aria-busy");
          if(initial||e.status===403){
            if(e.status===403)selected.clear();
            error.replaceChildren();area.inert=false;pager.element.hidden=true;
            ui.detailError(area,e.message,load);
          }else listReadError(error,e.message,load);
        }
      }
      pane.resume=load;
      load();
    }
    let preparing=false;
    async function restore(items,before){
      if(preparing||!editable())return;
      if(!items.length||items.length>200)throw Error("请选择 1 至 200 个变更项");
      preparing=true;
      const req={id:newID(),indices:items.map(x=>x.index),expected:originalRevision,before};
      const invoke=mode=>call("restore",{recovery:{...req,mode}},lifetime.signal);
      try{
        const p=await invoke("preview");if(!act())return;
        const check=recordModal("确认恢复历史配置",true,"wide"),summary=el("div",undefined,"au-body");
        Object.assign(req,{token:p.token,at:p.at});
        summary.append(el("p",(before?"恢复到操作前":"恢复到操作后")+" · 当前业务版本 "+req.expected+" · 共 "+p.changes.length+" 项变更"+(p.dns_changed?" · 将更新解析数据":""),"zone-warning"));
        for(const w of p.warnings||[])summary.append(el("p",w,"help"));
        for(const x of p.changes){
          const part=el("details",undefined,"au-change");
          part.append(el("summary",(labels[x.kind]||x.kind)+" · "+(x.after?.name||x.before?.name||x.id)));
          part.ontoggle=()=>{if(part.open&&part.children.length===1)part.append(diff(x.before,x.after));};
          if(p.changes.length<=3)part.open=true;summary.append(part);
        }
        const buttons=el("div",undefined,"dialog-actions"),stop=new AbortController();
        check.addEventListener("close",()=>stop.abort(),{once:true});
        const success=()=>{check.close();d.close();notice("恢复已提交，新的审计记录已生成。",true);updateSynchronization();api.load();};
        const verify=async()=>{
          const result=await invoke("result");if(result.committed)return success();
          notice("未查到提交回执，请稍后重新核对。");
        };
        let submitting=false;
        ui.drawerBusy(check,()=>submitting);
        const hold=recordHoldButton("长按 3 秒确认恢复",async()=>{
          submitting=hold.disabled=true;
          try{await invoke("apply");success();}
          catch(e){
            if(e.committed){check.close();d.close();notice(e.message);updateSynchronization();return}
            if(e.status&&e.status<500){notice(e.message);return;}
            summary.append(el("p","提交结果待核对 · 操作 ID "+req.id,"zone-warning"));
            buttons.append(button("核对回执",verify));await verify();
          }finally{submitting=false;}
        },stop.signal,p.changes.length>1?"需要长按3秒执行批量命令":"");
        buttons.append(button("取消",()=>check.close()),hold);check.append(summary,buttons);
      }finally{preparing=false;}
    }
    d.classList.add("audit-dialog");d.addEventListener("close",()=>d.classList.remove("audit-dialog"),{once:true});
    select(0);
  }
  return {open,diff};
})();
