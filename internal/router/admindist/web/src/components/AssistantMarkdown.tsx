// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

import { Fragment, useMemo, type ReactNode } from "react";
import { marked, type Token, type Tokens } from "marked";

// Map GFM tokens onto a closed set of React elements. Only React text children
// receive model text. Links retain their labels and images have no renderer.
function render(tokens: Token[], depth = 0): ReactNode {
  if (depth > 48) return null;
  const nested = (children?: Token[]) => render(children ?? [], depth + 1);
  return tokens.map((token, key) => {
    switch (token.type) {
      case "text": case "escape": return <Fragment key={key}>{"tokens" in token && token.tokens ? nested(token.tokens) : token.text}</Fragment>;
      case "html": return <Fragment key={key}>{token.raw}</Fragment>;
      case "paragraph": return <p key={key}>{nested(token.tokens)}</p>;
      case "strong": return <strong key={key}>{nested(token.tokens)}</strong>;
      case "em": return <em key={key}>{nested(token.tokens)}</em>;
      case "del": return <del key={key}>{nested(token.tokens)}</del>;
      case "link": return <Fragment key={key}>{nested(token.tokens)}</Fragment>;
      case "codespan": return <code key={key}>{token.text}</code>;
      case "code": return <pre key={key}><code>{token.text}</code></pre>;
      case "blockquote": return <blockquote key={key}>{nested(token.tokens)}</blockquote>;
      case "heading": return <p key={key}><strong>{nested(token.tokens)}</strong></p>;
      case "br": return <br key={key}/>;
      case "hr": return <hr key={key}/>;
      case "list": {
        const List = token.ordered ? "ol" : "ul";
        return <List key={key}>{token.items.map((item: Tokens.ListItem, i: number) => <li key={i}>{nested(item.tokens)}</li>)}</List>;
      }
      case "table": {
        const table = token as Tokens.Table;
        return <div key={key} className="overflow-auto rounded-lg border border-white/10"><table className="w-full border-collapse text-left text-sm">
          <thead className="bg-white/6 text-xs uppercase text-white/60"><tr>{table.header.map((cell,i) => <th key={i} className="whitespace-nowrap px-3 py-2">{nested(cell.tokens)}</th>)}</tr></thead>
          <tbody>{table.rows.map((row,i) => <tr key={i} className="border-t border-white/10 odd:bg-white/2.5">{row.map((cell,j) => <td key={j} className="px-3 py-2 text-white/82">{nested(cell.tokens)}</td>)}</tr>)}</tbody>
        </table></div>;
      }
      default: return null;
    }
  });
}

export function AssistantMarkdown({text}: {text:string}) {
  const content = useMemo(() => render(marked.lexer(text, {gfm:true})), [text]);
  return <div data-assistant-answer className="space-y-2 wrap-anywhere [&_ul]:list-disc [&_ol]:list-decimal [&_ul]:pl-6 [&_ol]:pl-6 [&_pre]:overflow-auto">
    <span className="sr-only">Assistant: </span>{content}
  </div>;
}
