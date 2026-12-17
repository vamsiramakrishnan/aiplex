// @ts-check

// The capture AudioContext owns resampling. Packet boundaries are independent
// of the audio device's render quantum. Never connect the mic to the speaker.
// The packet size and backlog come from the CLI (voice_limits.go) through
// audio.js as processorOptions.
class VoiceCapture extends AudioWorkletProcessor {
  /** @param {{ processorOptions: { frameBytes: number, backlog: number } }} options */
  constructor({ processorOptions: { frameBytes, backlog } }) {
    super()
    this.frameBytes = frameBytes
    this.backlog = backlog
    this.muted = false
    this.epoch = 0
    this.pending = 0
    this.frame = new DataView(new ArrayBuffer(frameBytes))
    this.offset = 0
    this.energy = 0
    this.port.onmessage = ({ data }) => {
      if (data === 'ack') {
        this.pending--
        return
      }
      this.muted = data.muted
      this.epoch = data.epoch
      this.reset()
    }
  }

  reset() {
    this.frame = new DataView(new ArrayBuffer(this.frameBytes))
    this.offset = 0
    this.energy = 0
  }

  /**
   * @param {Float32Array[][]} inputs
   * @returns {boolean}
   */
  process(inputs) {
    const samples = inputs[0]?.[0]
    if (this.muted || !samples) return true
    for (const sample of samples) {
      const value = Math.max(-1, Math.min(1, sample))
      this.energy += value * value
      this.frame.setInt16(this.offset, Math.round(value * (value < 0 ? 32768 : 32767)), true)
      this.offset += 2
      if (this.offset === this.frame.byteLength) {
        // A stalled tab must not buffer speech indefinitely or play it back
        // into a later turn. End capture if the backlog goes unread.
        if (this.pending >= this.backlog) {
          this.port.postMessage('overflow')
          return false
        }
        const pcm = this.frame.buffer
        const level = Math.sqrt(this.energy / (this.offset / 2))
        this.port.postMessage({ pcm, level, epoch: this.epoch }, [pcm])
        this.pending++
        this.reset()
      }
    }
    return true
  }
}

registerProcessor('voice-capture', VoiceCapture)
