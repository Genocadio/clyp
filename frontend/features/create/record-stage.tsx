'use client'

import { useCallback, useEffect, useRef, useState } from 'react'
import { Square, Video } from 'lucide-react'
import { RadarRings } from '@/components/ui/radar'

/* Loom-style clips stay short so the recording fits the per-file size limit. */
const MAX_RECORDING_SECONDS = 120
const RECORDING_MIME = 'video/webm'

function formatClock(totalSeconds: number): string {
  const minutes = Math.floor(totalSeconds / 60)
  const seconds = totalSeconds % 60
  return `${String(minutes).padStart(2, '0')}:${String(seconds).padStart(2, '0')}`
}

function recordingName(): string {
  const stamp = new Date().toISOString().slice(0, 16).replace(/[:T]/g, '-')
  return `recording-${stamp}.webm`
}

interface RecordStageProps {
  onRecorded: (file: File) => void
}

export function RecordStage({ onRecorded }: RecordStageProps) {
  const [supported, setSupported] = useState(true)
  const [recording, setRecording] = useState(false)
  const [seconds, setSeconds] = useState(0)
  const recorderRef = useRef<MediaRecorder | null>(null)
  const streamRef = useRef<MediaStream | null>(null)
  const chunksRef = useRef<Blob[]>([])
  const onRecordedRef = useRef(onRecorded)

  useEffect(() => {
    onRecordedRef.current = onRecorded
  }, [onRecorded])

  useEffect(() => {
    setSupported(typeof MediaRecorder !== 'undefined' && Boolean(navigator.mediaDevices?.getDisplayMedia))
  }, [])

  const stop = useCallback(() => {
    const recorder = recorderRef.current
    if (recorder && recorder.state !== 'inactive') recorder.stop()
  }, [])

  async function start() {
    let stream: MediaStream
    try {
      stream = await navigator.mediaDevices.getDisplayMedia({ video: true, audio: true })
    } catch {
      return
    }

    const recorder = new MediaRecorder(stream, { mimeType: RECORDING_MIME })
    chunksRef.current = []
    recorder.ondataavailable = (event) => {
      if (event.data.size > 0) chunksRef.current.push(event.data)
    }
    recorder.onstop = () => {
      stream.getTracks().forEach((track) => track.stop())
      const blob = new Blob(chunksRef.current, { type: RECORDING_MIME })
      chunksRef.current = []
      recorderRef.current = null
      streamRef.current = null
      setRecording(false)
      if (blob.size > 0) onRecordedRef.current(new File([blob], recordingName(), { type: RECORDING_MIME }))
    }
    stream.getVideoTracks()[0]?.addEventListener('ended', stop)

    recorderRef.current = recorder
    streamRef.current = stream
    setSeconds(0)
    setRecording(true)
    recorder.start(1000)
  }

  useEffect(() => {
    if (!recording) return
    const timer = window.setInterval(() => setSeconds((current) => current + 1), 1000)
    return () => window.clearInterval(timer)
  }, [recording])

  useEffect(() => {
    if (recording && seconds >= MAX_RECORDING_SECONDS) stop()
  }, [recording, seconds, stop])

  useEffect(
    () => () => {
      const recorder = recorderRef.current
      if (recorder && recorder.state !== 'inactive') recorder.stop()
      streamRef.current?.getTracks().forEach((track) => track.stop())
    },
    [],
  )

  return (
    <div className="flex flex-col items-center gap-4">
      <button
        type="button"
        onClick={recording ? stop : () => void start()}
        disabled={!supported}
        aria-label={recording ? 'Stop recording' : 'Start recording'}
        title={recording ? 'Stop recording' : 'Start recording'}
        className="relative grid size-40 place-items-center rounded-full outline-none transition-transform hover:scale-[1.02] focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50 disabled:hover:scale-100 md:size-56"
      >
        {recording ? (
          <span aria-hidden className="absolute inset-4 animate-ping rounded-full bg-destructive/25" />
        ) : (
          <RadarRings />
        )}
        <span
          aria-hidden
          className="relative grid size-28 place-items-center rounded-full bg-destructive text-destructive-foreground shadow-xl shadow-destructive/25 md:size-40"
        >
          {recording ? <Square className="size-10 fill-current md:size-12" /> : <Video className="size-12 md:size-16" />}
        </span>
      </button>
      <p className="font-mono text-lg tabular-nums text-muted-foreground" aria-live="off">
        {formatClock(seconds)}
      </p>
    </div>
  )
}
