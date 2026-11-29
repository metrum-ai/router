// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import{d as e}from"./admin-BeJlkBOT.js";import{i as t,o as n}from"./admin-Bq_2z2gG.js";var r=`// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// Executed only in the opaque frame by its standalone Websandbox bootstrap.
(() => {
  function element(tag, text) {
    const el = document.createElement(tag);
    if (text !== undefined) el.textContent = String(text);
    return el;
  }
  function render(node) {
    if (typeof node === "string") return document.createTextNode(node);
    const el = element(node.tag);
    if (node.binding) {
      el.textContent = "Loading…";
      const { name, args } = node.binding;
      window.Websandbox.default.connection.callRemoteMethod(name, args).then(table => {
        const view = element("table");
        const head = view.createTHead().insertRow();
        table.columns.forEach(col => head.append(element("th", col)));
        const body = view.createTBody();
        for (const values of table.rows) {
          const row = body.insertRow();
          values.forEach(value => row.append(element("td", value)));
        }
        el.replaceChildren(table.rows.length ? view : element("p", "No matching data."));
      }).catch(() => { el.textContent = "Report data unavailable."; });
    } else {
      node.children.forEach(child => el.append(render(child)));
    }
    return el;
  }
  function layout(event) {
    if (event.source !== parent || event.data?.type !== "console-layout") return;
    window.removeEventListener("message", layout);
    const style = element("style", "body{margin:12px;color:#eee;background:#131319;font:14px system-ui}section,div{margin-bottom:12px}h2,h3{margin:8px 0}table{border-collapse:collapse;width:100%}td,th{text-align:left;padding:5px 8px;border-bottom:1px solid #444}");
    document.head.append(style);
    document.body.replaceChildren(...event.data.nodes.map(render));
  }
  window.addEventListener("message", layout);
  parent.postMessage({type:"console-render-ready"}, "*");
})();
`;function i(i,a){let o=t(a.frameContent.replace(/^<head><\/head>/,``)),s=new Set,c=[...o.bindings],l=document.createElement(`iframe`);l.title=`Router report visual`,l.sandbox.add(`allow-scripts`),l.referrerPolicy=`no-referrer`,l.src=e(`api/assistant/sandbox/frame`);let u=new AbortController,d=`boot`,f,p=new Promise(e=>{f=e}),m=e=>l.contentWindow?.postMessage(e,`*`);function h(){window.removeEventListener(`message`,g),u.abort(),clearTimeout(_)}async function g(e){if(e.source!==l.contentWindow||e.origin!==`null`||u.signal.aborted)return;let t=e.data;if(!t||typeof t!=`object`)return;if(d===`boot`&&t.type===`service-message`&&t.methodName===`iframeInitialized`&&Array.isArray(t.arguments)&&t.arguments.length===0){d=`script`,m({type:`service-message`,callId:`render`,methodName:`runCode`,arguments:[r]});return}if(d===`script`&&t.type===`console-render-ready`){d=`ready`,m({type:`console-layout`,nodes:o.nodes}),f();return}if(d!==`ready`||t.type!==`message`||typeof t.callId!=`string`||!/^\d{1,12}$/.test(t.callId))return;let a=(e,n)=>{u.signal.aborted||m({type:`response`,callId:t.callId,success:e,result:n})};if(!Array.isArray(t.arguments)||t.arguments.length!==1||typeof t.methodName!=`string`||!Object.hasOwn(i,t.methodName)||!n(t.methodName,t.arguments[0])){a(!1);return}let p=t.arguments[0],h=c.findIndex(e=>e.name===t.methodName&&Object.keys(e.args).length===Object.keys(p).length&&Object.entries(e.args).every(([e,t])=>p[e]===t));if(h<0||s.has(t.callId))a(!1);else{s.add(t.callId),c.splice(h,1);try{a(!0,await i[t.methodName](p,u.signal))}catch{a(!1)}}}let _=window.setTimeout(()=>{h(),d!==`ready`&&l.replaceWith(document.createTextNode(`Visual unavailable.`))},3e4);return window.addEventListener(`message`,g),a.frameContainer.append(l),{iframe:l,promise:p,run:()=>Promise.resolve(),destroy(){h(),l.remove()}}}var a={create:i};export{a as default};