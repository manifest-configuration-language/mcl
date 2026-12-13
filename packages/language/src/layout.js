import { ContextTracker, ExternalTokenizer } from "@lezer/lr";
import { blankLineStart, dedent, indent, Comment, ListMarker, NegativeSign, RefName } from "./parser.terms.js";

class IndentLevel {
  constructor(parent, depth) {
    this.parent = parent;
    this.depth = depth;
    this.hash = (parent ? (parent.hash + parent.hash) << 8 : 0) + depth + (depth << 4);
  }
}

export const trackIndent = new ContextTracker({
  start: new IndentLevel(null, 0),
  shift(context, term, stack, input) {
    if (term === indent) return new IndentLevel(context, stack.pos - input.pos);
    if (term === dedent) return context.parent;
    return context;
  },
  hash: (context) => context.hash,
});

const newline = 10;
const carriageReturn = 13;
const space = 32;

const hash = 35;

export const indentation = new ExternalTokenizer((input, stack) => {
  const previous = input.peek(-1);
  // Only the unqualified special form has fixed arity. Preserve ordinary
  // identifiers (including a map key named ref) and imported methods.
  if (input.next === 114 && input.peek(1) === 101 && input.peek(2) === 102 && previous !== 46 && stack.canShift(RefName)) {
    let offset = 3;
    while (input.peek(offset) === space) offset++;
    if (input.peek(offset) === 40) {
      input.advance(3);
      input.acceptToken(RefName);
      return;
    }
  }
  if (input.next === hash && previous === space) {
    while (input.next !== -1 && input.next !== newline && input.next !== carriageReturn) input.advance();
    input.acceptToken(Comment);
    return;
  }
  if (input.next === 45) {
    const next = input.peek(1);
    if ((next === space || next === newline || next === carriageReturn) && stack.canShift(ListMarker)) {
      input.advance();
      input.acceptToken(ListMarker);
    } else if (next >= 48 && next <= 57 && stack.canShift(NegativeSign)) {
      input.advance();
      input.acceptToken(NegativeSign);
    }
    return;
  }
  if (previous !== -1 && previous !== newline && previous !== carriageReturn) return;

  let spaces = 0;
  while (input.next === space) {
    input.advance();
    spaces += 1;
  }

  if (input.next === newline || input.next === carriageReturn || input.next === hash) {
    const comment = input.next === hash;
    if (comment) {
      while (input.next !== -1 && input.next !== newline && input.next !== carriageReturn) input.advance();
    }
    if (input.next === carriageReturn) input.advance();
    if (input.next === newline) input.advance();
    input.acceptToken(comment ? Comment : blankLineStart);
  } else if (spaces > stack.context.depth) {
    input.acceptToken(indent);
  } else if (spaces < stack.context.depth) {
    input.acceptToken(dedent, -spaces);
  }
}, { contextual: true });
