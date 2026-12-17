// The capture AudioContext owns resampling. Packet boundaries are independent
// of the audio device's render quantum. Never connect the mic to the speaker.
class VoiceCapture extends AudioWorkletProcessor {
  constructor() {
    super()
    this.muted = false
    this.epoch = 0
    this.pending = 0
    this.reset()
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
    this.frame = new DataView(new ArrayBuffer(1024)) // 32 ms of mono PCM16
    this.offset = 0
    this.energy = 0
  }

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
        // into a later turn. End capture if a second of audio goes unread.
        if (this.pending >= 32) {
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
