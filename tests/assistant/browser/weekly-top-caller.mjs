// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import {isDeepStrictEqual as equal} from "node:util";
import {quotaPivot} from "./quota-assertions.mjs";

const weekMs=168*3600000;
const integer=n=>Number.isSafeInteger(n) && n>=0;
const exactKeys=(v,keys)=>v && equal(Object.keys(v).sort(),[...keys].sort());
const close=(a,b)=>typeof a==="number" && Math.abs(a-b)<=1e-10*Math.max(1,Math.abs(b));

function census(week,owners) {
  const from=Date.parse(week.period.from), to=Date.parse(week.period.to);
  if (to-from!==weekMs || !owners.length || new Set(owners.map(o=>o.id)).size!==owners.length) return;
  const totals=new Map();
  for (const r of week.rows) {
    const at=Date.parse(r.timeUtc), owner=owners.find(o=>o.id===r.callerId);
    if (!(at>=from && at<=to) || !owner || !owner.project || r.project!==owner.project ||
        ![r.totalTokens,r.inputTokens,r.outputTokens,r.latencyMs,r.status].every(integer) ||
        !Number.isFinite(r.costUsd) || typeof r.fallback!=="boolean") return;
    const a=totals.get(owner.id)??{requests:0,tokens:0,inputTokens:0,outputTokens:0,errors:0,fallbacks:0,latency:0,spendUsd:0};
    a.requests++; a.tokens+=r.totalTokens; a.inputTokens+=r.inputTokens; a.outputTokens+=r.outputTokens;
    a.errors+=Number(r.status>=400); a.fallbacks+=Number(r.fallback); a.latency+=r.latencyMs; a.spendUsd+=r.costUsd;
    totals.set(owner.id,a);
  }
  return totals;
}

function visibleAnswer(answer,owner,tokens) {
  // Consume complete factual clauses. An extra number, identity, negation or
  // qualification must not be masked by another correct statement.
  const escape=s=>s.replace(/[.*+?^${}()|[\]\\]/g,"\\$&");
  let text=answer.replace(/^Assistant:\s*/i,"").replaceAll("’","'").trim();
  const window=/(?:\b(?:over|in|during|for) the (?:last|past) (?:168 hours|7 days|seven days|week)|\((?:the )?(?:last|past) (?:168 hours|7 days|seven days)\)|\bthis week\b)/ig;
  text=text.replace(window," ").replace(/\s+/g," ").trim();
  const grouping=" (in the "+owner.project+" grouping)";
  text=text.replace(grouping,"");
  const clauses=text.split(/[.;\n]+/).map(c=>c.trim().replace(/^,+\s*/,"")).filter(Boolean);
  const key="(?:the )?"+escape(owner.id)+"(?: caller key)?";
  const magnitude="([0-9]{1,3}(?:,[0-9]{3})+|[0-9]+)";
  const rankings=[
    new RegExp("^"+key+" (?:used|consumed) the most(?: tokens)?\\s*[:,]?\\s*(?:with |at )?"+magnitude+" tokens?$","i"),
    new RegExp("^"+key+" (?:used|consumed) the most tokens\\s*:\\s*"+magnitude+"$","i"),
    new RegExp("^"+key+" (?:was|is) the (?:top|highest)[ -](?:usage )?caller(?: key)?(?: with| at|:) "+magnitude+" tokens?$","i")
  ];
  const match=rankings.map(re=>re.exec(clauses[0])).find(Boolean);
  if (!match || !clauses[0].includes(owner.id) || Number(match[1].replaceAll(",",""))!==tokens) return false;
  const quotaClauses=clauses.slice(1).join("; ").split(/,? so |; /i);
  const policy=/^(?:its|the|this key's) (?:effective )?(?:token )?quota is (?:explicitly )?unlimited(?: at the key (?:level|scope)| \(key-level policy\))?$/i;
  const noLimit=/^(?:there(?:'s| is) no finite (?:token )?(?:cap|limit)(?: or percentage-to-limit to calculate| to (?:calculate a percentage against|measure (?:it|progress) against|compare against))?|(?:a )?percentage-to-limit (?:isn't applicable|is not applicable)|(?:it|the key) has no finite (?:token )?limit)$/i;
  return quotaClauses.length>=2 && policy.test(quotaClauses[0]) && quotaClauses.slice(1).every(s=>noLimit.test(s));
}

function pivotBounds(rows,table,owners) {
  const dimensions=[["day.tokens","Daily","tokens"],["month.requests","Monthly","requests"],
    ["month.tokens","Monthly","tokens"],["lifetime_tokens","Lifetime","tokens"]];
  return rows.every(r=>{
    const policy=owners.find(o=>o.id===r.callerKey)?.effective;
    if (!policy) return false;
    const expected=[], labels=[];
    for (const [dimension,period,unit] of dimensions) {
      const amount=dimension.split(".").reduce((q,k)=>q?.[k],policy.quota);
      if (!amount) continue;
      const origin=policy.origins?.[dimension];
      if (!integer(amount) || !origin?.scope || !origin.source) return false;
      expected.push({dimension,amount,unit,...origin});
      labels.push(period+" "+amount.toLocaleString("en-US")+" "+unit+" ("+origin.source+", "+origin.scope+")");
    }
    const cells=table.rows.find(c=>c[table.headers.indexOf("Caller key")]===r.callerKey);
    return equal(r.bounds??[],expected) && cells?.[table.headers.indexOf("Other effective limits")]===(labels.join("; ")||"-");
  });
}

export function weeklyTopCaller(evidence,failed) {
  const {week,owners}=evidence.truth, [turn]=evidence.turns;
  if (!week || !owners || evidence.turns.length!==1 || !turn.started || turn.terminal!=="RUN_FINISHED" ||
      /truncated|additional records are omitted|row limit reached/i.test(turn.dom.text??"") ||
      turn.calls.some(failed) || turn.activityCount || turn.dom.otherVisuals ||
      ["alerts","cards","charts","controlledCharts","downloads","forms"].some(k=>turn.dom[k]?.length)) return false;
  const totals=census(week,owners);
  if (!totals?.size) return false;
  const ranked=[...totals].sort((a,b)=>b[1].tokens-a[1].tokens);
  const [id,top]=ranked[0], owner=owners.find(o=>o.id===id);
  if (ranked[1]?.[1].tokens===top.tokens || owner.effective?.quota?.unlimited!==true ||
      owner.effective.source!=="key" || owner.effective.scope!==id || !visibleAnswer(turn.dom.answer,owner,top.tokens)) return false;
  const calls=turn.calls.filter(c=>c.name!=="read_skill"), results=turn.results.filter(r=>r.name!=="read_skill");
  if (calls.length!==3 || !equal(calls.map(c=>c.name),results.map(r=>r.name))) return false;
  const tables=[...turn.dom.tables];
  const take=predicate=>{const i=tables.findIndex(predicate);return i<0?null:tables.splice(i,1)[0];};
  const seen=new Set();
  for (const [i,{name,args}] of calls.entries()) {
    const v=results[i].value, rows=v.rows;
    if (!Array.isArray(rows) || !rows.length) return false;
    if (name==="usageByCaller" || name==="getUsageBreakdown") {
      seen.add("usage");
      const registry=name==="usageByCaller";
      if (!["168h","7d"].includes(args.since) || rows.length!==totals.size) return false;
      const current=Object.hasOwn(v,"complete");
      if (registry && (current || v.period)) {
        if (!v.period || Date.parse(v.period.to)-Date.parse(v.period.from)!==weekMs ||
            !(Math.abs(Date.parse(v.period.to)-Date.parse(week.period.to))<=60000)) return false;
      }
      if (registry ? !exactKeys(v,["rows",...(v.period?["period"]:[]),...(current?["complete"]:[])]) ||
          (current && v.complete!==true) || ![["since"],["since","limit"]].some(keys=>exactKeys(args,keys)) ||
          (args.limit!==undefined && (!integer(args.limit) || rows.length>args.limit)) :
          !exactKeys(v,["from","to","scope","population","group_by","step","rows"]) || !equal(v.scope,{kind:"global"}) ||
          v.population!=="all_requests" || v.group_by!=="caller" || v.step!=="total" ||
          Date.parse(v.to)-Date.parse(v.from)!==weekMs || Math.abs(Date.parse(v.to)-Date.parse(week.period.to))>60000 ||
          !equal(args,{since:args.since,step:"total",group_by:"caller"})) return false;
      const ids=new Set();
      for (const row of rows) {
        const key=registry?row.key:row.callerKey, a=totals.get(key);
        if (!a || ids.has(key)) return false;
        ids.add(key);
        const expected=registry?{key,secondaryKey:owners.find(o=>o.id===key).project,requests:a.requests,
          totalTokens:a.tokens,errors:a.errors,fallbacks:a.fallbacks,avgLatencyMs:Math.trunc(a.latency/a.requests)}:
          {callerKey:key,requests:a.requests,tokens:a.tokens,errors:a.errors,fallbacks:a.fallbacks,inputTokens:a.inputTokens,outputTokens:a.outputTokens};
        const cost=registry?"costUsd":"spendUsd";
        if (!exactKeys(row,[...Object.keys(expected),cost]) || !close(row[cost],a.spendUsd) ||
            !Object.entries(expected).every(([k,v])=>row[k]===v)) return false;
      }
      if (registry) {
        const t=take(t=>t.source==="usage By Caller");
        const fields=["key","secondaryKey","requests","totalTokens","costUsd","errors","fallbacks","avgLatencyMs"];
        if (!t || !equal(t.headers,["key","secondary Key","requests","total Tokens","cost Usd","errors","fallbacks","avg Latency Ms"]) ||
            !equal(t.rows,rows.map(r=>fields.map(k=>String(r[k]))))) return false;
      }
    } else if (name==="getCallerQuota") {
      seen.add("detail");
      const quota="Unlimited (explicit) (key, "+id+").";
      if (!equal(args,{id}) || !(exactKeys(v,["rows"]) || (exactKeys(v,["rows","effective_quota"]) && equal(v.effective_quota,owner.effective))) || rows.length!==1 || rows[0].id!==id ||
          rows[0].kind!=="caller" || rows[0].project!==owner.project || rows[0].environment!==owner.environment || rows[0].quota!==quota) return false;
      const t=take(t=>t.source==="Caller API keys" && t.headers.includes("Effective quota"));
      const fields=["id","kind","owner","project","environment","status","created","expiry","lastUsed","permissions","groups","quota"];
      const headers=["ID","Kind","Owner","Project","Environment","Status","Created","Expiry","Last used","Permissions","Groups","Effective quota"];
      const expected={id,kind:"caller",project:owner.project,environment:owner.environment,quota};
      if (!t || !equal(t.headers,headers) || !exactKeys(rows[0],fields) ||
          !fields.every(k=>rows[0][k]===(expected[k]??"")) ||
          !equal(t.rows,[fields.map(k=>expected[k]||"-")])) return false;
    } else if (name==="listCallers" || name==="getCallerQuotaPivot") {
      seen.add("inventory");
      if (!equal(args,{}) || !exactKeys(v,["rows"])) return false;
      if (name==="getCallerQuotaPivot") {
        const table=take(t=>t.source==="Caller quotas by user");
        if (!table || !quotaPivot({columns:["User","Caller key","Daily request limit","Remaining requests","Quota source","Quota scope"],witnesses:{}},evidence) ||
            !pivotBounds(rows,table,owners)) return false;
      } else {
        const t=take(t=>t.source==="Caller API keys" && !t.headers.includes("Effective quota"));
        if (!t || rows.length!==owners.length || t.rows.length!==owners.length) return false;
        for (const o of owners) {
          const row=rows.find(r=>r.id===o.id), cells=t.rows.find(r=>r[t.headers.indexOf("ID")]===o.id);
          const fields={ID:["id",o.id],Kind:["kind","caller"],Owner:["owner",o.owner],Project:["project",o.project],
            Environment:["environment",o.environment],Status:["status",o.status],Created:["created",o.created],Expiry:["expiry",""],
            "Last used":["lastUsed",""],Permissions:["permissions",o.permissions],Groups:["groups",o.allow.join(", ")],
            Honeytoken:["honeytoken",o.honeytoken]};
          if (!row || !cells || !equal(row.allow,o.allow) || !exactKeys(row,["allow",...Object.values(fields).map(([k])=>k)]) ||
              !equal(t.headers,Object.keys(fields)) || cells.length!==t.headers.length ||
              !Object.entries(fields).every(([label,[k,v]])=>row[k]===v &&
                cells[t.headers.indexOf(label)]===(typeof v==="boolean"?(v?"yes":"no"):v||"-"))) return false;
        }
      }
    } else return false;
  }
  return seen.size===3 && tables.length===0;
}
