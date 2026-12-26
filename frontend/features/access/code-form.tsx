'use client'

import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react'
import { ArrowRight, Loader2, ScanLine } from 'lucide-react'
import { ClypLogo } from '@/components/ui/clyp-logo'
import { ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { NearbyOrbit } from '@/components/ui/nearby-orbit'
import { OtpInput } from '@/components/ui/otp-input'
import { Radar } from '@/components/ui/radar'
import { useApi } from '@/lib/api/api-context'
import { ApiError } from '@/lib/api/client'
import type { ResolveResult } from '@/lib/api/types'
import { useNearby, type NearbyDevice } from '@/lib/nearby/nearby-context'
import { checkAccessCode, CODE_LENGTH, LEGACY_CODE_LENGTH } from '@/lib/damm'
import { isQrScanningSupported, QrScannerSheet, type ScanTarget } from './qr-scanner-sheet'
import type { RoomJoinResponse } from '@/lib/api/types'

const ACCESS_CODE_LENGTH = CODE_LENGTH
const MISTYPED_CODE = 'Invalid code.'

interface CodeFormProps {
  expectedShareId?: string
  initialCode?: string
  onResolved: (code: string, resolution: ResolveResult) => void
  onRoomRequested: (code: string, response: RoomJoinResponse) => void
  onScanned: (target: ScanTarget) => void
  onInviteNearbyPeer?: (peer: NearbyDevice) => void
}

export function CodeForm({ expectedShareId, initialCode = '', onResolved, onRoomRequested, onScanned, onInviteNearbyPeer }: CodeFormProps) {
  const { api } = useApi()
  const { self: nearbySelf, peers: nearbyPeers } = useNearby()
  const [code, setCode] = useState(initialCode)
  const [fieldError, setFieldError] = useState<string | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)
  const [scannerOpen, setScannerOpen] = useState(false)
  const [scanSupported, setScanSupported] = useState(false)
  const lastAutoResolvedRef = useRef<string>('')
  const [roomPinRequired, setRoomPinRequired] = useState(false)
  const [roomPin, setRoomPin] = useState('')
  const [roomPinError, setRoomPinError] = useState<string | null>(null)

  const resolve = useCallback(async (value: string, pin = '', roomOnly = false) => {
    // The last digit is a check digit: a typo is caught here, before any request.
    const check = checkAccessCode(value)
    if (check === 'typo') {
      setFieldError(MISTYPED_CODE)
      return
    }
    if (check === 'incomplete') {
      setFieldError('Enter the 7-digit code.')
      return
    }
    setFieldError(null)
    setError(null)
    setBusy(true)
    try {
      // Rooms only use 7-digit codes; an older 6-digit code can only be a link share.
      if (!expectedShareId && check === 'valid') {
        try {
          const roomRequest = await api.requestRoomJoin(value, pin, nearbySelf?.name ?? '')
          setRoomPinRequired(false)
          setRoomPin('')
          onRoomRequested(value, roomRequest)
          return
        } catch (roomError) {
          if (roomError instanceof ApiError && roomError.status === 404) {
            setRoomPinRequired(false)
            if (roomOnly) {
              setFieldError('That room is no longer active.')
              return
            }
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
  }, [api, expectedShareId, nearbySelf?.name, onResolved, onRoomRequested])

  const handleCodeChange = useCallback((next: string) => {
    setCode(next)
    setFieldError(null)
    setRoomPinRequired(false)
    setRoomPin('')
    setRoomPinError(null)
    if (next.length === ACCESS_CODE_LENGTH && !busy) void resolve(next)
  }, [busy, resolve])

  useEffect(() => {
    let active = true
    void isQrScanningSupported().then((supported) => {
      if (active) setScanSupported(supported)
    })
    return () => {
      active = false
    }
  }, [])

  useEffect(() => {
    if (!initialCode) {
      lastAutoResolvedRef.current = ''
      return
    }
    if (lastAutoResolvedRef.current === initialCode) return
    lastAutoResolvedRef.current = initialCode
    setCode(initialCode)
    void resolve(initialCode)
  }, [initialCode, resolve])

  useEffect(() => {
    if (!expectedShareId) return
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
      <div className="flex flex-col items-center gap-2">
        <div className="relative grid size-64 place-items-center">
          <Radar>
            <ClypLogo className="size-12" aria-hidden />
          </Radar>
          <NearbyOrbit
            peers={nearbyPeers}
            radiusPct={45}
            onSelectPeer={(peer) => {
              if (busy) return
              if (peer.status === 'in_room' && peer.room_code) {
                setCode(peer.room_code)
                void resolve(peer.room_code, '', true)
                return
              }
              if (peer.status === 'available' && onInviteNearbyPeer) {
                onInviteNearbyPeer(peer)
              }
            }}
          />
        </div>
        {nearbySelf?.name && nearbyPeers.length > 0 ? (
          <p className="text-xs text-muted-foreground">
            Visible nearby as <span className="font-medium text-foreground">{nearbySelf.name}</span>
          </p>
        ) : null}
      </div>

      <form onSubmit={handleSubmit} noValidate className="flex w-full flex-col items-center gap-6">
        <OtpInput
          label="Access code"
          value={code}
          onChange={handleCodeChange}
          length={ACCESS_CODE_LENGTH}
          invalid={Boolean(fieldError)}
          disabled={busy}
        />
        {fieldError ? <p role="alert" className="text-sm text-destructive">{fieldError}</p> : null}
        {!fieldError && code.length === LEGACY_CODE_LENGTH ? (
          <p className="text-xs text-muted-foreground">Older 6-digit code? Press continue.</p>
        ) : null}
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
        <div className="flex items-center gap-2 self-center rounded-full bg-background p-2 neu-raised">
          {scanSupported ? (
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
          ) : null}
          <Button
            type="submit"
            size="icon-lg"
            className="size-14 rounded-full"
            disabled={busy || (code.length !== ACCESS_CODE_LENGTH && code.length !== LEGACY_CODE_LENGTH) || (roomPinRequired && roomPin.length < 4)}
            aria-label="Continue"
            title="Continue"
          >
            {busy ? <Loader2 className="size-6 animate-spin" aria-hidden /> : <ArrowRight className="size-6" aria-hidden />}
          </Button>
        </div>
      </form>

      {scanSupported ? (
        <QrScannerSheet open={scannerOpen} onClose={() => setScannerOpen(false)} onScan={handleScanned} />
      ) : null}
    </section>
  )
}
