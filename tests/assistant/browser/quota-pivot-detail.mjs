// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import { isDeepStrictEqual as equal } from "node:util";
import { quotaPolicy } from "./quota-assertions.mjs";

const show = n => n.toLocaleString("en-US");
const escape = s => s.replace(/[.*+?^${}()|[\]\\]/g,"\\$&");

// Only consume claims whose field, value and origin can be bound. Unknown
// prose (including a second competing limit) keeps the strict failure.
function answerMatches(answer, row, monthly) {
  const id = escape(row.callerKey), owner = escape(row.user);
  const text = answer.toLowerCase().replace(/^assistant:\s*/,"").replace(/\s+/g," ").trim();
  const prefix = new RegExp("^for (?:the )?(?:active caller |active )?"+id+
    "(?: caller(?: key)?)?(?: \\(active\\)| \\(user "+owner+"\\))?[:,] ");
  if (!prefix.test(text) || (/\bactive\b/.test(text) && row.status!=="active")) return false;
  let rest = text.replace(prefix,"");
  for (const [period,amount,source,scope] of [["daily",row.dailyRequestLimit,row.source,row.scope],
    ["monthly",monthly.amount,monthly.source,monthly.scope]]) {
    const noun = escape(source.replaceAll("_"," ")), place = escape(scope);
    const origins = [noun+" at scope "+place, noun+" \\(scope: "+place+"\\)",noun+" \\("+place+" scope\\)",place+" "+noun];
    if (scope===row.callerKey) origins.push(noun+" scope",noun);
    const limit = new RegExp("^(?:the )?(?:effective )?"+period+" request limit(?: is |: )(?:"+amount+"|"+show(amount)+")"+
      "(?: requests)?(?:"+(period==="daily" ? "; "+row.remainingRequests+" remaining\\. origin: |" : "")+",? (?:set at |from )?(?:the )?|\\. origin: )(?:"+origins.join("|")+")"+
      (period==="daily" ? "(?:; "+row.remainingRequests+" (?:daily )?requests remain|, with "+row.remainingRequests+" requests remaining)?[.;] ?" : "[.] ?"));
    if (!limit.test(rest)) return false;
    rest=rest.replace(limit,"");
  }
  return ["","monthly remaining balance isn’t provided in this view.",
    "the quota view reports "+row.remainingRequests+" daily requests remaining.",
    "the report shows live remaining requests for the daily limit, but not monthly usage or remaining allowance."].includes(rest);
}

export function quotaPivotDetail(turn,a,policy) {
  if (!quotaPolicy(policy,a.expected) || policy.quota.unlimited || !turn || turn.calls.length!==1 ||
      turn.results.length!==1 || turn.calls[0].name!=="getCallerQuotaPivot" || !turn.calls[0].ended ||
      turn.calls[0].result!=="OK" || !equal(turn.calls[0].args,{}) || turn.results[0].name!=="getCallerQuotaPivot") return false;
  const matches = turn.results[0].value.rows.filter(r=>r.callerKey===a.caller);
  if (matches.length!==1) return false;
  const row=matches[0], day=policy.quota.day?.requests, daily=policy.origins?.["day.requests"];
  if (!Number.isSafeInteger(day) || day<=0 || !daily || row.dailyRequestLimit!==day ||
      row.source!==daily.source || row.scope!==daily.scope || row.unlimited!==false ||
      !Number.isSafeInteger(row.remainingRequests) || row.remainingRequests<0 || row.remainingRequests>day) return false;
  const bounds=[], cells=[];
  for (const [dimension,label,unit,value] of [
    ["day.tokens","Daily","tokens",policy.quota.day?.tokens],
    ["month.requests","Monthly","requests",policy.quota.month?.requests],
    ["month.tokens","Monthly","tokens",policy.quota.month?.tokens],
    ["lifetime_tokens","Lifetime","tokens",policy.quota.lifetime_tokens]]) {
    if (!value) continue;
    const origin=policy.origins?.[dimension];
    if (!Number.isSafeInteger(value) || value<0 || !origin?.source || !origin.scope) return false;
    bounds.push({dimension,amount:value,unit,source:origin.source,scope:origin.scope});
    cells.push(label+" "+show(value)+" "+unit+" ("+origin.source+", "+origin.scope+")");
  }
  if (!equal(row.bounds,bounds)) return false;
  const monthly=bounds.find(b=>b.dimension==="month.requests");
  if (!monthly || !answerMatches(turn.dom.answer,row,monthly)) return false;
  if (turn.dom.tables.length!==1) return false;
  const [table]=turn.dom.tables;
  const headers=["User","Caller key","Daily request limit","Remaining requests","Other effective limits","Quota source","Quota scope"];
  const visible=table.rows.filter(r=>r[1]===a.caller);
  return table.source==="Caller quotas by user" && equal(table.headers,headers) &&
    equal(visible,[[row.user,a.caller,show(day),show(row.remainingRequests),cells.join("; "),daily.source,daily.scope]]);
}
