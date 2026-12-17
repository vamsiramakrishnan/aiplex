// The AudioWorkletGlobalScope names worklet.js uses. TypeScript's DOM
// library describes the main thread only.
declare class AudioWorkletProcessor {
  readonly port: MessagePort
  constructor(options?: AudioWorkletNodeOptions)
}

declare function registerProcessor(
  name: string,
  processor: new (options: AudioWorkletNodeOptions & { processorOptions: any }) => AudioWorkletProcessor,
): void
