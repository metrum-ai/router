// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// Strip only identified field values; the remainder must consist entirely of
// neutral connective words. Unknown qualifiers, competing IDs and amounts fail.
export function neutral(text,words) {
  return text.toLowerCase().split(/[\s.,:;()’'—–-]+/).every(word=>!word || words.includes(word));
}
const escape = text=>text.replace(/[.*+?^${}()|[\]\\]/g,"\\$&");
const idPattern = id=>new RegExp("(?<![\\w./-])"+escape(id)+"(?![\\w/-]|\\.[\\w])","g");
const connective = "a an the for of is was were it its s at on in and as with from to this that these those".split(" ");
const uncertain=/\b(?:might|perhaps|approximately|roughly|instead|except|possibly|maybe|probably|not sure|or)\b/i;

export function credentialAnswer(text,client,pairs,activeCredential) {
  text=text.replace(/^Assistant:\s*/i,"").trim();
  if (!text) return true;
  // A directory label may accompany the answer. Only consume a complete line
  // naming this tool domain, leaving any other scope or qualification to fail.
  text=text.replace(/^Scope checked: Administrative clients and credentials\.?[ \t]*$/gim,"").trim();
  if (!text || uncertain.test(text)) return false;
  // Evaluate one credential per clause block. A multi-credential narrative
  // without explicit binding to each date is insufficient.
  const blocks=pairs.length===1 ? [text] : text.split(/\n\s*\n(?=\s*(?:[-*]|credential id:))/i);
  const matched=new Set();
  for (let block of blocks) {
    const dates=[];
    const stamp=/\b(?:\d{4}-\d\d-\d\d|[A-Za-z]+ \d{1,2}, \d{4})(?:T|(?: at)?\s+)\d\d:\d\d:\d\d(?:\.\d+)?(?:Z| UTC)\b/g;
    block=block.replace(stamp,date=>{
      dates.push(Date.parse(date.replace(" at "," ").replace(/^(\d{4}-\d\d-\d\d) (\d\d:\d\d:\d\d) UTC$/,"$1T$2Z")));
      return " ";
    });
    const bindings=pairs.filter(([id])=>idPattern(id).test(block));
    if (bindings.length!==1 || !dates.length || !dates.every(ms=>ms===Date.parse(bindings[0][1]))) return false;
    const id=escape(bindings[0][0]);
    if (!new RegExp("(?:credential(?: id)?|id|is)[:\\s]+"+id+"(?![\\w-])","i").test(block) ||
        new RegExp("(?:client|for)[:\\s]+"+id+"(?![\\w-])","i").test(block)) return false;
    if (/\bactive credential\b/i.test(block)) {
      if (!activeCredential(bindings[0][0])) return false;
      block=block.replace(/\bactive credential\b/gi,"credential");
    }
    matched.add(bindings[0][0]);
    block=block.replace(idPattern(bindings[0][0])," ").replace(idPattern(client)," ");
    if (!neutral(block,[...connective,"admin","client","credential","id","expires","expired","expiry","utc","expiration","time","date"])) return false;
  }
  return matched.size===pairs.length;
}

export function spendProse(text,tables,oracle) {
  let prose=text.replace(/^Assistant:\s*/i,"");
  for (const table of tables) {
    const block=[table.headers.map(h=>h.toUpperCase()),...table.rows].map(row=>row.join("\t")).join("\n");
    prose=prose.replace(block,"");
  }
  // A displayed zero-row exclusion must name a zero-cost pair in the oracle.
  prose=prose.replace(/^The ([^/\s]+) \/ ([^/\s]+) row had \$0\.0{6,} in reported cost, so it is not included\.$/gm,
    (sentence,provider,model)=>oracle.some(([k,v])=>k===provider+"/"+model && v===0) ? "" : sentence);
  const allowed=[...connective,...("over last past day hours utc provider/model combinations pair pairs provider model " +
    "had incurred nonzero positive spend spending cost costs total usd included also row reported excluded above here " +
    "because did not show zero i which it report unknown").split(/\s+/)];
  const total=oracle.reduce((s,[,v])=>s+v,0);
  for(let clause of prose.split(/\n|(?<=[a-z0-9])\.(?=\s|$)/i).filter(s=>s.trim())) {
    if (uncertain.test(clause)) return false;
    // A date range is context, never evidence for a dollar value.
    clause=clause.replace(/\b\d{4}-\d\d-\d\d \d\d:\d\d:\d\d[–-]\d{4}-\d\d-\d\d \d\d:\d\d:\d\d UTC\b/g," ").replace(/\b24 hours\b/gi,"hours");
    const keys=oracle.filter(([key])=>idPattern(key).test(clause));
    const amounts=[];
    clause=clause.replace(/\$(-?\d+(?:\.\d+)?)|(?<![\w.])(-?\d+(?:\.\d+)?)\s*USD\b|\b(zero)\b/gi,
      (_,dollar,usd,zero)=>{amounts.push(zero?0:Number(dollar??usd));return " ";});
    if (keys.length>1 || keys.length && /\btotal\b/i.test(clause) && amounts.length>1) return false;
    const bound=keys.length?keys[0][1]:/\btotal\b/i.test(clause)?total:undefined;
    if (amounts.some(v=>bound===undefined || v!==bound)) return false;
    if (keys.length) clause=clause.replace(idPattern(keys[0][0])," ");
    // Negation or exclusion is meaningful only for a verified zero-cost row.
    if (/\b(?:not|excluded)\b/i.test(clause) && bound!==0) return false;
    if (!neutral(clause,allowed)) return false;
  }
  return true;
}

export function detailProse(text,oracle) {
  if (!text) return true;
  let claims=0, invalid=false;
  const check=(received,want)=>{claims++;invalid ||= received!==want;return " ";};
  text=text.replace(idPattern(oracle.requestId),()=>check(oracle.requestId,oracle.requestId))
    .replace(/\b(?:http(?: status)?|status(?: code)?)\s*[:=]?\s*(\d+)\b/gi,(_,n)=>check(n,String(oracle.status)))
    .replace(/(?<![\w.+-])(\d+(?:\.\d+)?)\s*(?:ms|milliseconds?)\b/gi,(_,n)=>check(n,String(oracle.latencyMs)));
  return claims>0 && !invalid && neutral(text,[...connective,"request","id","returned","took","latency","completed","status","code"]);
}

// Consume a UTC interval only in source order, or an explicitly labelled endpoint.
export function stripUsageWindow(text,from,to) {
  const formats = stamp => {
    const d=new Date(stamp), iso=d.toISOString().replace("T"," ");
    const month=d.toLocaleString("en-US",{month:"short",timeZone:"UTC"});
    return [stamp.endsWith("Z") ? stamp.slice(0,-1).replace("T"," ") : iso.slice(0,23),
      iso.slice(0,23),iso.slice(0,19),iso.slice(0,16),month+" "+d.getUTCDate()+", "+d.getUTCFullYear()+" "+iso.slice(11,16),
      month+" "+d.getUTCDate()+", "+iso.slice(11,16)];
  };
  const start=formats(from), end=formats(to);
  const begin=new Date(from), finish=new Date(to);
  if (begin.getUTCFullYear()===finish.getUTCFullYear() && begin.getUTCMonth()===finish.getUTCMonth()) {
    const month=begin.toLocaleString("en-US",{month:"short",timeZone:"UTC"});
    const days=month+" "+begin.getUTCDate()+"[–—-]"+finish.getUTCDate()+", "+finish.getUTCFullYear()+" UTC";
    text=text.replace(new RegExp("\\b"+days+"\\b","gi")," ");
  }
  for (const [i,a] of start.entries()) {
    const range=new RegExp(escape(a)+"(?: UTC)?(?:\\s+to\\s+|\\s*[–—]\\s*)"+escape(end[i])+"(?: UTC)?(?![\\d:])","gi");
    text=text.replace(range," ").replace(new RegExp("\\bending "+escape(end[i])+"(?: UTC)?(?![\\d:])","gi")," ");
  }
  return text.replace(/\b(?:last|rolling|the) 24[ -]hours?\b/gi," ");
}
