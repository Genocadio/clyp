'use client'

import { useCallback, useEffect, useState, type FormEvent } from 'react'
import { ArrowRight, Inbox, Loader2, ScanLine } from 'lucide-react'
import { ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { OtpInput } from '@/components/ui/otp-input'
import { Radar } from '@/components/ui/radar'
import { useApi } from '@/lib/api/api-context'
import { ApiError } from '@/lib/api/client'
import type { ResolveResult } from '@/lib/api/types'
import { ACCESS_CODE_PATTERN } from '@/lib/validation'
import { QrScannerSheet, type ScanTarget } from './qr-scanner-sheet'
import type { RoomJoinResponse } from '@/lib/api/types'

const ROOM_CODE_LENGTH = 6
const SHARE_CODE_LENGTH = 8

interface CodeFormProps {
  expectedShareId?: string
  initialCode?: string
  onResolved: (code: string, resolution: ResolveResult) => void
  onRoomRequested: (code: string, response: RoomJoinResponse) => void
  onScanned: (target: ScanTarget) => void
}

export function CodeForm({ expectedShareId, initialCode = '', onResolved, onRoomRequested, onScanned }: CodeFormProps) {
  const { api } = useApi()
  const [code, setCode] = useState(initialCode)
  const [codeLength, setCodeLength] = useState(
    initialCode.length === SHARE_CODE_LENGTH || Boolean(expectedShareId) ? SHARE_CODE_LENGTH : ROOM_CODE_LENGTH,
  )
  const [fieldError, setFieldError] = useState<string | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)
  const [scannerOpen, setScannerOpen] = useState(false)
  const [roomPinRequired, setRoomPinRequired] = useState(false)
  const [roomPin, setRoomPin] = useState('')
  const [roomPinError, setRoomPinError] = useState<string | null>(null)

  const resolve = useCallback(async (value: string, pin = '') => {
    if (!ACCESS_CODE_PATTERN.test(value)) {
      setFieldError('Enter a 6-digit room code or an 8-digit share code.')
      return
    }
    setFieldError(null)
    setError(null)
    setBusy(true)
    try {
      if (!expectedShareId && value.length === ROOM_CODE_LENGTH) {
        try {
          const roomRequest = await api.requestRoomJoin(value, pin)
          setRoomPinRequired(false)
          setRoomPin('')
          onRoomRequested(value, roomRequest)
          return
        } catch (roomError) {
          if (roomError instanceof ApiError && roomError.status === 404) {
            setRoomPinRequired(false)
          } else if (roomError instanceof ApiError && roomError.code === 'pin_required') {
            setRoomPinRequired(true)
            return
          } else if (roomError instanceof ApiError && ['pin_invalid', 'invalid_pin'].includes(roomError.code)) {
            setRoomPinRequired(true)
            setRoomPin('')
            setRoomPinError('That PIN is incorrect. Try again.')
            return
          } else if (roomError instanceof ApiError && roomError.code === 'pin_changed') {
            setRoomPinRequired(true)
            setRoomPinError('The PIN changed. Enter the current PIN and try again.')
            return
          } else {
            throw roomError
          }
        }
      }
      const resolution = await api.resolveCode(value)
      if (expectedShareId && resolution.share.id !== expectedShareId) throw new ApiError(404, 'code_not_found', 'That code is not valid for this share.')
      onResolved(value, resolution)
    } catch (caught) {
      setError(caught)
    } finally {
      setBusy(false)
    }
  }, [api, expectedShareId, onResolved, onRoomRequested])

  const handleCodeChange = useCallback((next: string) => {
    setCode(next)
    setFieldError(null)
    setRoomPinRequired(false)
    setRoomPin('')
    setRoomPinError(null)
    if (next.length === codeLength && !busy) void resolve(next)
  }, [busy, codeLength, resolve])

  useEffect(() => {
    if (initialCode) {
      setCode(initialCode)
      setCodeLength(initialCode.length === SHARE_CODE_LENGTH ? SHARE_CODE_LENGTH : ROOM_CODE_LENGTH)
      void resolve(initialCode)
    }
  }, [initialCode, resolve])

  useEffect(() => {
    if (!expectedShareId) return
    setCodeLength(SHARE_CODE_LENGTH)
    setCode('')
    setFieldError(null)
    setError(null)
  }, [expectedShareId])

  const handleScanned = useCallback(
    (target: ScanTarget) => {
      setScannerOpen(false)
      if ('roomCode' in target) handleCodeChange(target.roomCode)
      else onScanned(target)
    },
    [handleCodeChange, onScanned],
  )

  function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    void resolve(code, roomPin)
  }

  return (
    <section className="mx-auto flex min-h-0 w-full max-w-xl flex-1 flex-col items-center justify-center gap-8 rounded-3xl bg-background p-4 neu-raised sm:p-8">
      <h2 className="text-xl font-semibold text-foreground">Enter code</h2>
      <div className="flex justify-center">
        <Radar>
          <Inbox className="size-8" aria-hidden />
        </Radar>
      </div>

      <form onSubmit={handleSubmit} noValidate className="flex w-full flex-col items-center gap-6">
        <OtpInput
          label="Access code"
          value={code}
          onChange={handleCodeChange}
          length={codeLength}
          invalid={Boolean(fieldError)}
          disabled={busy}
        />
        <button
          type="button"
          className="text-sm text-muted-foreground underline-offset-4 hover:text-foreground hover:underline"
          onClick={() => {
            setCodeLength((current) => current === ROOM_CODE_LENGTH ? SHARE_CODE_LENGTH : ROOM_CODE_LENGTH)
            setCode('')
            setFieldError(null)
            setError(null)
            setRoomPinRequired(false)
            setRoomPin('')
          }}
        >
          {codeLength === ROOM_CODE_LENGTH ? 'Use an 8-digit share code' : 'Use a 6-digit room code'}
        </button>
        {fieldError ? <p role="alert" className="text-sm text-destructive">{fieldError}</p> : null}
        {roomPinRequired ? (
          <div className="flex w-full flex-col gap-2">
            <input
              type="password"
              inputMode="numeric"
              autoComplete="off"
              maxLength={8}
              aria-label="Room PIN"
              placeholder="Room PIN"
              value={roomPin}
              disabled={busy}
              onChange={(event) => {
                setRoomPin(event.currentTarget.value.replace(/\D/g, ''))
                setRoomPinError(null)
              }}
              aria-invalid={roomPinError ? true : undefined}
              aria-describedby={roomPinError ? 'room-pin-error' : undefined}
              className="h-14 rounded-2xl border border-input bg-background text-center font-mono text-2xl tracking-[0.4em] text-foreground outline-none neu-pressed placeholder:text-base placeholder:tracking-normal placeholder:text-muted-foreground focus-visible:ring-2 focus-visible:ring-ring aria-invalid:border-destructive"
            />
            {roomPinError ? <p id="room-pin-error" role="alert" className="text-sm text-destructive">{roomPinError}</p> : null}
          </div>
        ) : null}
        {error ? (
          <div className="w-full">
            <ErrorAlert error={error} />
          </div>
        ) : null}
        <div className="flex items-center gap-2 self-end rounded-full bg-background p-2 neu-raised">
          <Button
            type="button"
            variant="outline"
            size="icon-lg"
            className="size-14 rounded-full"
            onClick={() => setScannerOpen(true)}
            aria-label="Scan QR code"
            title="Scan QR code"
          >
            <ScanLine className="size-6" aria-hidden />
          </Button>
          <Button
            type="submit"
            size="icon-lg"
            className="size-14 rounded-full"
            disabled={busy || code.length !== codeLength || (roomPinRequired && roomPin.length < 4)}
            aria-label="Continue"
            title="Continue"
          >
            {busy ? <Loader2 className="size-6 animate-spin" aria-hidden /> : <ArrowRight className="size-6" aria-hidden />}
          </Button>
        </div>
      </form>

      <QrScannerSheet open={scannerOpen} onClose={() => setScannerOpen(false)} onScan={handleScanned} />
    </section>
  )
}
