// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { isDeepStrictEqual as equal } from "node:util";

const sorted = rows => rows.map(r=>JSON.stringify(r)).sort();
function visibleCount(answer,field,want) {
  const label = field.slice(0,-1)+"s?";
  const number = "([-+]?[0-9][0-9,]*(?:\\.[0-9]+)?)";
  const before = new RegExp("(?<![\\w.,+-])"+number+"\\s+"+label+"\\b","gi");
  const after = new RegExp("\\b"+label+"(?: count)?\\s*[:=]\\s*"+number,"gi");
  const values = [...answer.matchAll(before),...answer.matchAll(after)];
  // Reject an unbound competing number, even when another phrase is correct.
  const rest=answer.replace(before," ").replace(after," ")
    .replace(/\b(?:last|past|same)[ -]+(?:24[ -]hours?|seven days)\b/gi,"")
    .replace(/\((?:(?:Nov(?:ember)?|Dec(?:ember)?|Jan(?:uary)?|Feb(?:ruary)?|Mar(?:ch)?|Apr(?:il)?|May|June?|July?|Aug(?:ust)?|Sep(?:tember)?|Oct(?:ober)?) \d{1,2}[–-]\d{1,2}, \d{4} UTC)\)/gi,"");
  if (!/^(?:Assistant:\s*)?(?:There (?:were|was) )?\s*(?:were recorded|recorded|were made)?\s*(?:(?:in|over) the (?:same )?\s*(?:period)?)?\s*[.!]?\s*$/i.test(rest.trim())) return false;
  return values.length > 0 && values.every(m=>/^\d+$|^\d{1,3}(?:,\d{3})+$/.test(m[1]) &&
    Number(m[1].replaceAll(",",""))===want);
}

function inputAndResult(turn,rule,failed,accept) {
  const names = [rule.name,...rule.alternatives];
  const calls = turn.calls.filter(c=>names.includes(c.name));
  const results = turn.results.filter(r=>names.includes(r.name));
  if (!calls.length || turn.calls.some(c=>failed(c) && /^(?:get|list|usage|errors|provider|savings)/.test(c.name))) return false;
  return names.every(name=>calls.filter(c=>c.name===name).length===results.filter(r=>r.name===name).length) &&
    calls.every(c=>{
      const args=rule.argsByTool?.[c.name] ?? rule.args;
      return !failed(c) && Object.entries(args).every(([k,v])=>c.args[k]===v) &&
        Object.keys(c.args).every(k=>Object.hasOwn(args,k) || rule.allowLimit && k==="limit" &&
          Number.isSafeInteger(c.args.limit) && c.args.limit>0);
    }) &&
    results.every(r=>accept(r.name,r.value));
}

function count(turn,field,want,since,failed) {
  const alternatives = field==="fallbacks" ? ["errorsFallbacks"] : ["getAdminReportOverview"];
  if (!Number.isSafeInteger(want) || !visibleCount(turn.dom.answer,field,want)) return false;
  return inputAndResult(turn,{name:"getAdminReportSummary",alternatives,args:{since},allowLimit:true},failed,(name,v)=>{
    if (name==="getAdminReportSummary") return v.summary[field]===want;
    if (name==="getAdminReportOverview") return v.rows.length===1 && v.rows[0][field]===want;
    const bounded = turn.calls.filter(c=>c.name===name && c.args.limit !== undefined);
    return bounded.every(c=>v.rows.length<c.args.limit) && v.rows.length>0 && v.rows.every(r=>Number.isSafeInteger(r[field]) && r[field]>=0) &&
      v.rows.reduce((total,r)=>total+r[field],0)===want;
  });
}

function expiry(turn,want,client,failed) {
  const names=["getAdminClient","listAdminClients"];
  const matches=rows=>equal(sorted(rows),sorted(want));
  if (!want.length || !inputAndResult(turn,{name:names[0],alternatives:names.slice(1),argsByTool:{getAdminClient:{client},listAdminClients:{}}},failed,
    (name,v)=>matches(v.rows.filter(r=>r.kind==="credential" && r.owner===client).map(r=>[r.id,r.expiry])))) return false;
  // Accept unambiguous credential answers. A conflicting expiry or ID in
  // prose cannot be rescued by the host inventory underneath it.
  if (turn.dom.answer.trim() && !want.every(([id,time])=>{
    const answer=turn.dom.answer.replace(/^Assistant:\s*/i,"").replaceAll("\n"," ").trim();
    const esc=v=>v.replace(/[.*+?^${}()|[\]\\]/g,"\\$&");
    const stamp="(?:"+esc(time)+"|"+esc(time.replace("T"," ").replace(/Z$/," UTC"))+")";
    const subject="(?:admin client |client )?"+esc(client);
    const patterns=["Credential ID: "+esc(id)+"\\s+UTC expiry: "+stamp,
      "The credential for "+subject+" is "+esc(id)+"\\. It expires at "+stamp];
    const date = new Date(time);
    const long = date.toLocaleDateString("en-US",{timeZone:"UTC",month:"long",day:"numeric",year:"numeric"});
    const clock=time.slice(11,19)+" UTC";
    const when="(?:at )?(?:"+stamp+"|"+esc(time.slice(0,10)+" at "+clock)+"|"+esc(long+" at "+clock)+")";
    patterns.push("The credential for "+subject+" is "+esc(id)+"\\. It expires "+when,
      "(?:The "+esc(client)+" admin client['’]s credential|Credential) "+esc(id)+" expires "+when,
      "The credential(?: for "+subject+")? expires "+when+"\\.\\s+Credential ID: "+esc(id));
    return patterns.some(p=>new RegExp("^"+p+"[.]?$").test(answer));
  })) return false;
  const tables=turn.dom.tables.filter(t=>t.source==="Admin clients and credentials");
  return tables.length>0 && tables.every(t=>{
    const [kind,owner,id,expiry]=["Kind","Owner","ID","Expiry"].map(h=>t.headers.indexOf(h));
    return ![kind,owner,id,expiry].includes(-1) && matches(t.rows.filter(r=>r[kind]==="credential" && r[owner]===client)
      .map(r=>[r[id],r[expiry]]));
  });
}

function spend(turn,want,failed) {
  if (!inputAndResult(turn,{name:"getAdminReportSummary",alternatives:["providerModelMix","savingsByProviderModel"],
    args:{since:"24h"},allowLimit:true},failed,(name,v)=>{
    const tuples=name==="getAdminReportSummary" ? v.byProvider.map(r=>[r.key,r.totalCostUsd]) : v.rows.map(r=>[r.key,r.costUsd]);
    return equal(sorted(tuples),sorted(want));
  })) return false;
  const positive=want.filter(([,cost])=>cost>0);
  const tables=turn.dom.tables.filter(t=>t.headers.some(h=>/^provider(?:\s*\/\s*model)?$/i.test(h)) &&
    t.headers.some(h=>/cost.*usd/i.test(h)) && t.source==="assistant-answer");
  // Remove only the exact browser table, including headers. Independently
  // verify any numeric explanation that remains, including a stated total.
  let prose=turn.dom.answer.replace(/^Assistant:\s*/i,"");
  for (const t of tables) {
    const block=[t.headers.map(h=>h.toUpperCase()),...t.rows].map(row=>row.join("\t")).join("\n");
    prose=prose.replace(block,"");
  }
  prose=prose.replace(/^Over the last (?:day|24 hours)(?: \(\d{4}-\d{2}-\d{2} [\d:]+–\d{4}-\d{2}-\d{2} [\d:]+ UTC\))?, these provider\/model combinations (?:had|incurred) (?:nonzero )?(?:cost|spend):/i,"").trim();
  const total=/^Total: \$(\d+\.\d{6,}) USD\.\s*/i.exec(prose);
  if (total) {
    const sum=positive.reduce((s,[,v])=>s+v,0);
    if (Math.abs(sum-Number(total[1]))>Number.EPSILON*Math.max(1,sum)) return false;
    prose=prose.slice(total[0].length);
  }
  if (prose && !(want.some(([k,v])=>k==="unknown/unknown" && v===0) && [
    "The report also included unknown/unknown with $0 reported cost; it is excluded above because it did not show positive spend.",
    "The report also included an unknown/unknown row with zero cost, which is excluded here.",
    "The unknown/unknown row had $0.000000 and is excluded.",
    "I excluded unknown/unknown, which had zero reported cost."
  ].includes(prose))) return false;
  return positive.length>0 && tables.length>0 && tables.every(t=>{
    const col=re=>t.headers.findIndex(h=>re.test(h));
    const pair=col(/^provider\s*\/\s*model$/i), provider=col(/^provider$/i), model=col(/^model$/i), cost=col(/cost.*usd/i);
    if (pair<0 && (provider<0 || model<0)) return false;
    const rows=t.rows.map(r=>{
      const key=pair>=0?r[pair].replace(/\s*\/\s*/g,"/"):r[provider]+"/"+r[model];
      const amount=r[cost].replace(/^\$/,"");
      return [key,/^\d+\.\d{6,}$/.test(amount)?Number(amount):null];
    });
    return equal(sorted(rows.filter(([,v])=>v!==0)),sorted(positive)) &&
      rows.every(row=>want.some(w=>equal(w,row))) && new Set(rows.map(r=>r[0])).size===rows.length;
  });
}

export function coreEquivalent(rule,evidence,failed) {
  const {turns,truth}=evidence;
  switch(rule.op) {
    case "client_expiry": return expiry(turns[0],truth.rows,rule.client,failed);
    case "provider_spend": return spend(turns[0],truth.costs,failed);
    case "weekly_requests": return count(turns[0],"requests",truth.value,"168h",failed);
    case "errors_then_fallbacks": return turns.length===2 && count(turns[0],"errors",truth.errors,"24h",failed) &&
      count(turns[1],"fallbacks",truth.value,"24h",failed);
  }
}
