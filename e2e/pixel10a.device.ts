// Pixel 10a (Android 16, 6.3", 20:9, 1080x2424 physical, DPR 2.625 -> about 412x915 CSS px).
export const PIXEL_10A_USER_AGENT =
  'Mozilla/5.0 (Linux; Android 16; Pixel 10a) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Mobile Safari/537.36';

export const PIXEL_10A = {
  viewport: { width: 412, height: 915 },
  screen: { width: 412, height: 915 },
  deviceScaleFactor: 2.625,
  isMobile: true,
  hasTouch: true,
  userAgent: PIXEL_10A_USER_AGENT,
};
