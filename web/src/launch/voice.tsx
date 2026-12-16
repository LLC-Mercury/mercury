// Speech on public pages: reading answers aloud and dictating a question.
import { useCallback, useEffect, useRef, useState } from "react";

/** The page asks for at most a minute of speech and 10 MB, as the server does. */
export const maxRecordingMs = 60_000;
export const maxRecordingBytes = 10 << 20;

/**
 * useReadAloud reads one text at a time: with the page's speech model when
 * `speak` is given, otherwise with the browser's own voice. toggle(id, text)
 * starts a reading, or stops it when that id is already being read.
 */
export function useReadAloud(speak: ((text: string) => Promise<Blob>) | undefined, lang: string) {
  const [playing, setPlaying] = useState<string | null>(null);
  const [loading, setLoading] = useState<string | null>(null);
  const audio = useRef<HTMLAudioElement | null>(null);
  const url = useRef<string | null>(null);
  const turn = useRef(0);

  const stop = useCallback(() => {
    turn.current++;
    window.speechSynthesis?.cancel();
    audio.current?.pause();
    audio.current = null;
    if (url.current) URL.revokeObjectURL(url.current);
    url.current = null;
    setPlaying(null);
    setLoading(null);
  }, []);
  useEffect(() => stop, [stop]);

  const toggle = useCallback(
    async (id: string, text: string) => {
      const was = playing === id || loading === id;
      stop();
      if (was) return;
      const mine = turn.current;
      if (!speak) {
        const synth = window.speechSynthesis;
        if (!synth) return;
        const u = new SpeechSynthesisUtterance(text);
        u.lang = /[а-яё]/i.test(text) || lang === "ru" ? "ru-RU" : "en-US";
        u.onend = u.onerror = () => turn.current === mine && setPlaying(null);
        setPlaying(id);
        synth.speak(u);
        return;
      }
      setLoading(id);
      try {
        const blob = await speak(text);
        if (turn.current !== mine) return;
        const a = new Audio();
        url.current = URL.createObjectURL(blob);
        a.src = url.current;
        a.onended = a.onerror = () => turn.current === mine && stop();
        audio.current = a;
        setLoading(null);
        setPlaying(id);
        await a.play();
      } catch (e) {
        if (turn.current === mine) stop();
        throw e;
      }
    },
    [speak, lang, playing, loading, stop],
  );
  const available = !!speak || (typeof window !== "undefined" && "speechSynthesis" in window);
  return { playing, loading, toggle, available };
}

export type RecorderState = "idle" | "recording" | "working";

const mimeChoices = ["audio/webm;codecs=opus", "audio/webm", "audio/ogg;codecs=opus", "audio/mp4"];

/** recordingSupported: a microphone and MediaRecorder are there. */
export const recordingSupported = () =>
  typeof navigator !== "undefined" && !!navigator.mediaDevices?.getUserMedia && typeof MediaRecorder !== "undefined";

/**
 * useRecorder records from the microphone, up to a minute or 10 MB, and hands
 * the recording to `transcribe`; its text goes to `onText`. Failures go to
 * `onError` (a refused microphone arrives as a DOMException).
 */
export function useRecorder(transcribe: (audio: Blob) => Promise<string>, onText: (text: string) => void, onError: (e: unknown) => void) {
  const [state, setState] = useState<RecorderState>("idle");
  const rec = useRef<MediaRecorder | null>(null);
  const timer = useRef<number>(0);
  const dropped = useRef(false);

  const release = () => {
    window.clearTimeout(timer.current);
    rec.current?.stream.getTracks().forEach((t) => t.stop());
  };
  useEffect(
    () => () => {
      dropped.current = true;
      if (rec.current?.state === "recording") rec.current.stop();
      release();
    },
    [],
  );

  const stop = useCallback(() => {
    if (rec.current?.state === "recording") rec.current.stop();
  }, []);

  const start = useCallback(async () => {
    if (state !== "idle") return;
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
      const mimeType = mimeChoices.find((m) => MediaRecorder.isTypeSupported(m));
      const r = new MediaRecorder(stream, mimeType ? { mimeType } : undefined);
      const chunks: Blob[] = [];
      let size = 0;
      r.ondataavailable = (e) => {
        chunks.push(e.data);
        size += e.data.size;
        if (size >= maxRecordingBytes * 0.95 && r.state === "recording") r.stop();
      };
      r.onstop = async () => {
        release();
        if (dropped.current) return;
        const blob = new Blob(chunks, { type: r.mimeType || mimeType || "audio/webm" });
        if (blob.size === 0) return setState("idle");
        setState("working");
        try {
          onText(await transcribe(blob));
        } catch (e) {
          onError(e);
        } finally {
          if (!dropped.current) setState("idle");
        }
      };
      rec.current = r;
      r.start(1000);
      timer.current = window.setTimeout(stop, maxRecordingMs);
      setState("recording");
    } catch (e) {
      release();
      onError(e);
    }
  }, [state, transcribe, onText, onError, stop]);

  return { state, start, stop };
}

export function MicIcon({ recording }: { recording: boolean }) {
  return recording ? (
    <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
      <rect x="4" y="4" width="10" height="10" rx="2" fill="currentColor" />
    </svg>
  ) : (
    <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
      <rect x="6.5" y="2" width="5" height="9" rx="2.5" fill="none" stroke="currentColor" strokeWidth="1.4" />
      <path d="M3.5 8.5a5.5 5.5 0 0 0 11 0M9 14v2.5" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
    </svg>
  );
}
