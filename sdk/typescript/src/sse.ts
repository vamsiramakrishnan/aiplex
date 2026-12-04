/** Standards-aware SSE framing; callers own reconnect, authorization and retry policy. */
import { createParser } from "eventsource-parser";

export async function consumeSSE(stream: ReadableStream<Uint8Array>, onEvent: (event: string, data: string) => void, signal?: AbortSignal): Promise<void> {
  const reader = stream.getReader();
  const abort = () => { void reader.cancel().catch(() => undefined); };
  signal?.addEventListener("abort", abort, { once: true });
  const decoder = new TextDecoder();
  const parser = createParser({
    maxBufferSize: 1_048_576,
    onEvent: (event) => { if (!signal?.aborted) onEvent(event.event || "message", event.data); },
    onError: (error) => { if (error.type === "max-buffer-size-exceeded") throw new Error("Event too large"); },
  });
  try {
    while (!signal?.aborted) {
      const { done, value } = await reader.read();
      if (signal?.aborted) break;
      if (done) { parser.feed(decoder.decode()); break; }
      parser.feed(decoder.decode(value, { stream: true }));
    }
  } finally {
    parser.reset(); // EOF never dispatches an unterminated event.
    signal?.removeEventListener("abort", abort);
    await reader.cancel().catch(() => undefined);
    reader.releaseLock();
  }
}
