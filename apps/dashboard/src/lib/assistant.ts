/** The assistant's providers, models and money figures, for Settings and the stack editor. */
export const PROVIDERS = {
  none: "Off",
  anthropic: "Claude",
  openai: "OpenAI-compatible",
} as const;

/** Models offered for Claude; any other id can be typed. */
export const CLAUDE_MODELS = ["claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"];

/** Where an OpenAI-compatible server usually answers. */
export const OPENAI_EXAMPLES = [
  { name: "OpenAI", url: "https://api.openai.com/v1" },
  { name: "Ollama", url: "http://localhost:11434/v1" },
  { name: "LM Studio", url: "http://localhost:1234/v1" },
  { name: "OpenRouter", url: "https://openrouter.ai/api/v1" },
  { name: "OpenCode Go", url: "https://opencode.ai/inference/go/v1" },
];

/** Dollars, to the cent, or to two significant digits below a cent: "$0.12", "$0.00004". */
export function dollars(n: number): string {
  return `$${n >= 0.01 ? n.toFixed(2) : n.toPrecision(2)}`;
}

/** What a usage window is called. */
export const LIMIT_WINDOWS: Record<string, string> = { rolling: "5 hours", weekly: "Week", monthly: "Month" };
