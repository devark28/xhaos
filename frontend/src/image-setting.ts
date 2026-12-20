// "Accepts images" per model (Settings → Models). The server tries an image
// and learns when a model refuses it; the owner can force yes or no.
import type { Provider, ModelImages } from './types.ts';

export const imageSettings = ['auto', 'yes', 'no'] as const;
export type ImageSetting = (typeof imageSettings)[number];

export const imageSettingLabel: Record<ImageSetting, string> = { auto: 'auto', yes: 'yes', no: 'no' };

/** What one model's image state is, with the defaults for a model never seen. */
export function imagesOf(provider: Pick<Provider, 'images'>, model: string): ModelImages {
  const found = provider.images?.[model];
  const setting = imageSettings.includes(found?.setting as ImageSetting) ? (found!.setting as ImageSetting) : 'auto';
  return { setting, learned: found?.learned, learnedAt: found?.learnedAt };
}

const months = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

/** "20 Dec" (the server's UTC date; an unreadable date is left out). */
export function shortDate(iso: string | undefined): string {
  const date = iso ? new Date(iso) : undefined;
  return date && !Number.isNaN(date.getTime()) ? `${date.getUTCDate()} ${months[date.getUTCMonth()]}` : '';
}

/** The "learned" line for a model, or '' when nothing was learned. */
export function learnedNote(images: ModelImages): string {
  if (images.learned !== 'no') return '';
  const when = shortDate(images.learnedAt);
  return when ? `learned: no images, ${when}` : 'learned: no images';
}

/** Whether images are sent to the model right now (the owner's setting wins). */
export function sendsImages(images: ModelImages): boolean {
  return images.setting === 'yes' || (images.setting !== 'no' && images.learned !== 'no');
}
