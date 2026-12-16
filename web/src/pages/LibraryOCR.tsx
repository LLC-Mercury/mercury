import { useState } from "react";
import { useI18n } from "../i18n";
import type { Provider } from "../api";
import { ModelPicker } from "./ModelPicker";

export type OCRValue = { credential_id: string; model: string };

export const noOCR: OCRValue = { credential_id: "", model: "" };

const text = {
  ru: {
    title: "Распознавание сканов",
    on: "Читать сканы и картинки моделью со зрением",
    hint: "Каждая страница скана или картинка уходит модели и оплачивается по её тарифу: примерно как несколько тысяч токенов на страницу. Результаты запоминаются, повторная индексация бесплатна.",
    detail:
      "Работают картинки PNG, JPG, WebP, GIF и PDF, где страницы — вложенные картинки (JPEG или несжатые RGB и серые). До 200 страниц на документ, картинки сжимаются до 2048 пикселей.",
    pick: "Выберите провайдера и модель, которая умеет читать картинки.",
    formats: "Картинки: PNG, JPG, WebP, GIF (распознаются моделью).",
    recognizing: "Распознаём",
    progress: (done: number, total: number) => `Распознаём, ${done} из ${total}`,
  },
  en: {
    title: "Scan recognition",
    on: "Read scans and pictures with a vision model",
    hint: "Each scanned page or picture is sent to the model and billed at its rate: roughly a few thousand tokens a page. Results are remembered, so reindexing is free.",
    detail:
      "Works for PNG, JPG, WebP and GIF pictures and for PDFs whose pages are embedded images (JPEG, or plain RGB and gray). Up to 200 pages per document; pictures are scaled down to 2048 pixels.",
    pick: "Choose a provider and a model that can read pictures.",
    formats: "Pictures: PNG, JPG, WebP, GIF (read by the model).",
    recognizing: "Recognizing",
    progress: (done: number, total: number) => `Recognizing, ${done} of ${total}`,
  },
};

export function useOCRText() {
  const { lang } = useI18n();
  return text[lang === "ru" ? "ru" : "en"];
}

export function ocrFormatsNote(lang: string) {
  return text[lang === "ru" ? "ru" : "en"].formats;
}

/** ocrOf reads the saved recognition model of a library. */
export function ocrOf(l: { ocr?: OCRValue | null }): OCRValue {
  return l.ocr ?? noOCR;
}

/** ocrToSend clears a half-filled setting, so recognition is off unless both are chosen. */
export function ocrToSend(v: OCRValue): OCRValue {
  return v.credential_id && v.model.trim() ? { ...v, model: v.model.trim() } : noOCR;
}

/**
 * OCRPicker turns scan recognition on and picks the vision model. It is off
 * by default because every page costs a model call.
 */
export function OCRPicker(props: {
  orbitId: string;
  providers: Provider[];
  value: OCRValue;
  onChange: (v: OCRValue) => void;
}) {
  const { orbitId, providers, value, onChange } = props;
  const tx = useOCRText();
  const [enabled, setEnabled] = useState(value.credential_id !== "");
  return (
    <fieldset className="embedding-picker library-ocr">
      <legend className="field-label">{tx.title}</legend>
      <label className="check">
        <input
          type="checkbox"
          checked={enabled}
          onChange={(e) => {
            setEnabled(e.target.checked);
            onChange(e.target.checked ? { credential_id: providers[0]?.id ?? "", model: "" } : noOCR);
          }}
        />
        {tx.on}
      </label>
      <p className="field-hint">{tx.hint}</p>
      {enabled && (
        <>
          <ModelPicker
            orbitId={orbitId}
            providers={providers}
            credentialId={value.credential_id}
            model={value.model}
            onChange={(credential_id, model) => onChange({ credential_id, model })}
          />
          {!value.model && <p className="field-hint">{tx.pick}</p>}
          <p className="field-hint">{tx.detail}</p>
        </>
      )}
    </fieldset>
  );
}
