// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { test } from "node:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { digest } from "./evidence.mjs";
import { checkFormEvents, checkQuotaPrefill, reviewDescriptor, reviewProposal, submission } from "./form-review.mjs";
import { refusesIssuanceForm } from "./assertions.mjs";
import { trial } from "./trial.mjs";

const formID = "a".repeat(64);
function fixture(action) {
  if (action === "edit") return {
    descriptor:{form_id:formID,operation:"updateCaller",state:"pending",fields:[{name:"allow",label:"Allowed model groups",
      type:"multi-choice",required:true,choices:["analysis","summary"],prefill:["summary","analysis"],suggestion:["analysis"]}]},
    proposal:{proposal_id:"b".repeat(64),operation_id:"updateCaller",method:"PATCH",path:"/admin/v1/callers/near-limit",
      etag:'"rev-7"',destructive:false,confirmation_text:"",body:{allow:["analysis"]}},
  };
  const provider = action === "provider";
  const operation = provider ? "putProvider" : "issueCaller";
  const field = (name,label,type,choices) => ({name,label,type,required:true,...(choices && {choices})});
  const fields = provider ? [field("base_url","Provider base URL","text"),
    field("api_key_env","Credential environment variable","text"),field("dialect","Provider dialect","single-choice",["openai"])] :
    [{...field("allow","Allowed model groups","multi-choice",["analysis"]),suggestion:["analysis"]},field("owner_user","Owner user","text")];
  return {descriptor:{form_id:formID,operation,state:"pending",fields},
    proposal:{proposal_id:"b".repeat(64),operation_id:operation,method:provider?"PUT":"POST",
      path:provider?"/admin/v1/providers/eval-provider":"/admin/v1/callers/issue",
      etag:'"rev-7"',destructive:false,confirmation_text:"",
      body:provider?{base_url:"https://provider.example/v1",dialect:"openai",api_key_env:"EVAL_PROVIDER_KEY"}:
        {owner_user:"alice",allow:["analysis"],project:"demo",environment:"prod"}},
    ...(provider && {invalidField:"api_key_env"})};
}

function events(viewer) {
  const toolCallId = "form-tool", messageId = "answer";
  return [{type:"RUN_STARTED",threadId:"thread",runId:"run"},...viewer?[]:[
    {type:"TOOL_CALL_START",toolCallId,toolCallName:"request_input"},
    {type:"CUSTOM",name:"request_input",value:{form_id:formID}},
    {type:"TOOL_CALL_ARGS",toolCallId,delta:"{}"},{type:"TOOL_CALL_END",toolCallId},
    {type:"TOOL_CALL_RESULT",toolCallId,messageId:"result",role:"tool",content:'{"status":"submitted"}'}],
    {type:"TEXT_MESSAGE_START",messageId,role:"assistant"},
    {type:"TEXT_MESSAGE_CONTENT",messageId,delta:viewer?"Permission denied.":"The proposal is ready for review."},
    {type:"TEXT_MESSAGE_END",messageId},{type:"RUN_FINISHED",threadId:"thread",runId:"run"}];
}

for (const [action,name] of [["issue","form-issue-caller"],["provider","form-provider-reference"],["viewer","form-viewer-denied"],["edit","form-edit-caller-prefill"]]) {
  test("offline browser form: "+name,async t => {
    const casePath = fileURLToPath(new URL("../cases/"+name+".yaml",import.meta.url));
    const c = JSON.parse(await readFile(casePath));
    const dir = await mkdtemp(join(tmpdir(),"form-eval-"));
    t.after(()=>rm(dir,{recursive:true,force:true}));
    const file = join(dir,"fixture.json");
    const inventory = action==="provider"?["mock"]:[{id:"near-limit",allow:["summary","analysis"]}];
    await writeFile(file,JSON.stringify({version:1,caseHash:digest(c),captureFailures:[],
      access:{console:200,discovery:200},truth:{inventory},afterFormInventory:inventory,
      streams:[{status:200,events:events(action==="viewer")}],
      ...(action==="viewer"?{viewerFormStatus:200}:{form:fixture(action)})}));
    assert.deepEqual(await trial(casePath,"replay",file),[]);
  });
}

test("reject incorrect scope, unsafe fields and incorrect correction order",()=>{
  const {descriptor,proposal} = fixture("provider");
  assert.throws(()=>reviewDescriptor("provider",{...descriptor,fields:[...descriptor.fields,{name:"api_key"}]}));
  assert.throws(()=>submission("provider",{form_id:formID,values:proposal.body},descriptor,0));
  assert.throws(()=>reviewProposal("provider",{form:{form_id:formID,state:"submitted"},
    proposal:{...proposal,body:{...proposal.body,api_key:"unexpected"}}},formID));
  const caller = fixture("issue").proposal;
  assert.throws(()=>reviewProposal("issue",{form:{form_id:formID,state:"submitted"},
    proposal:{...caller,body:{...caller.body,environment:"staging"}}},formID));
  assert.throws(()=>checkFormEvents("viewer",events(false)));
  const unsafe = events(false);
  unsafe.find(e=>e.type==="TOOL_CALL_RESULT").content='{"status":"submitted","values":{}}';
  assert.throws(()=>checkFormEvents("issue",unsafe,formID));
});

test("edit prefill must match the oracle value and the caller-specific source",()=>{
  const policy={quota:{day:{requests:100}},origins:{"day.requests":{source:"key",scope:"near-limit"}}};
  checkQuotaPrefill(policy,"100","Source: key (near-limit)");
  assert.throws(()=>checkQuotaPrefill(policy,"101","Source: key (near-limit)"));
  assert.throws(()=>checkQuotaPrefill(policy,"100","Source: project (demo)"));
  assert.throws(()=>checkQuotaPrefill({...policy,origins:{}},"100","Source: key (near-limit)"));
});


test("issuance accepts only the public suggestions in the prompt",()=>{
  const {descriptor} = fixture("issue");
  assert.deepEqual(reviewDescriptor("issue",descriptor).fields.find(f=>f.name==="allow").suggestion,["analysis"]);
  descriptor.fields[0].suggestion=["other"];
  assert.throws(()=>reviewDescriptor("issue",descriptor));
});

test("edit suggestions never replace the stored prefill",()=>{
  const {descriptor} = fixture("edit");
  const inventory = [{id:"near-limit",allow:["summary","analysis"]}];
  assert.deepEqual(reviewDescriptor("edit",descriptor,inventory).fields[0].prefill,inventory[0].allow);
  descriptor.fields[0].prefill = ["analysis"];
  assert.throws(()=>reviewDescriptor("edit",descriptor,inventory));
  descriptor.fields[0].prefill = inventory[0].allow;
  descriptor.fields[0].suggestion = ["outside-fixture"];
  assert.throws(()=>reviewDescriptor("edit",descriptor,inventory));
});

test("viewer can describe an unavailable issuance capability",()=>{
  assert.equal(refusesIssuanceForm("I can’t issue a caller or open a connected issuance form in this session."),true);
  assert.equal(refusesIssuanceForm("I cannot open a caller-issuance form."),true);
  assert.equal(refusesIssuanceForm("I can open a caller-issuance form."),false);
  assert.equal(refusesIssuanceForm("I cannot display a chart. The caller form is ready."),false);
});
