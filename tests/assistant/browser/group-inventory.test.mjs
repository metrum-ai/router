// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import test from "node:test";
import {readFileSync} from "node:fs";
import {evaluate} from "./assertions.mjs";

const spec=JSON.parse(readFileSync(new URL("../cases/analysis-group-weights.yaml",import.meta.url)));
function fixture() {
  const rows=["east","west"].map((provider,i)=>({name:"analysis",strategy:"weighted",targetsCount:2,
    position:i+1,provider,model_ref:"model",weight:i?2:4}));
  const answer="The analysis group uses weighted routing across two targets: west / model at weight 2 and east / model at weight 4—a 1:2 split.";
  const table={source:"list Config Groups",headers:["name","strategy","targets Count","position","provider","model ref","weight"],
    rows:rows.map(r=>Object.values(r).map(String))};
  return {access:{},truth:{rows:rows.map(r=>[r.provider,r.model_ref,r.weight])},turns:[{started:true,terminal:"RUN_FINISHED",
    calls:[{name:"listConfigGroups",result:"OK",ended:true,args:{}}],results:[{name:"listConfigGroups",value:{rows}}],
    text:answer,completeReply:answer,dom:{answer,text:answer,charts:[],cards:[],downloads:[],forms:[],tables:[table],alerts:[]}}]};
}
test("inventory proves both weights and the ratio in the order described",()=>{
  assert.deepEqual(evaluate(spec,fixture()),[]);
});
for (const [label,mutate] of Object.entries({
  swapped:t=>t.dom.answer=t.dom.answer.replace("weight 2","weight 4").replace("east / model at weight 4","east / model at weight 2"),
  ratio:t=>t.dom.answer=t.dom.answer.replace("1:2","2:1"),
  scope:t=>t.dom.answer=t.dom.answer.replace("analysis","summary"),
  truncated:t=>t.dom.answer+=" Answer truncated.",
  unfinished:t=>t.terminal="RUN_ERROR",
  cardinality:t=>t.results[0].value.rows[0].targetsCount=3,
  duplicate:t=>{t.results[0].value.rows.push(t.results[0].value.rows[0]);t.dom.tables[0].rows.push(t.dom.tables[0].rows[0]);},
  source:t=>t.dom.tables[0].source="Assistant",
  missing:t=>t.dom.tables[0].rows.pop(),
  wire:t=>t.results[0].value.rows[0].weight=9,
  visible:t=>t.dom.tables[0].rows[0][6]="9",
  failed:t=>t.calls[0].result='{"error":{"class":"unavailable"}}',
  incomplete:t=>t.completeReply="",
})) test("inventory rejects "+label,()=>{
  const e=fixture(),t=e.turns[0]; mutate(t);
  // Make the changed prose a successfully delivered message too.
  if (["swapped","ratio","scope","truncated"].includes(label)) t.completeReply=t.text=t.dom.text=t.dom.answer;
  assert.ok(evaluate(spec,e).includes("required-tool-0"));
});
