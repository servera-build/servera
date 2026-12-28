/**
 * The words the server's messages begin with when they do not begin with a name. A message that
 * begins with one of a service, a host or a field keeps it as it is written.
 */
const openers =
  /^(a|actor|add|already|an|another|approve|at|automatic|base|before|between|block|both|branch|cancel|cannot|category|change|check|checksum|choose|collection|commit|connect|connection|copy|could|cross-origin|databases|deploy|deployment|device|each|email|enter|environment|every|filters|final|from|give|grant|high|internal|invalid|it|its|joining|key|kind|login|missing|mode|name|names|no|not|nothing|one|only|open|paste|plain|point-in-time|previews|public|put|query|read|rebuilds|repo|requiring|restore|role|rows|say|send|set|setup|some|start|step|stop|streaming|table|test|that|the|there|these|this|threshold|token|too|traffic|turn|two-step|type|unknown|unreadable|until|update|upload|variable|wait|you|your)(?=[\s,:'’]|$)/

/** The server's message as a sentence on the screen: `the name is taken` begins with a capital, and `isn't` is written `isn’t` like the words around it. */
export function sentence(message: string): string {
  const text = message.replace(/(?<=\p{L})'(?=\p{L})/gu, '’')
  return openers.test(text) ? text[0].toUpperCase() + text.slice(1) : text
}
