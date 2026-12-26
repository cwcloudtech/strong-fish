import type React from "react";

// The <media-player> custom element (see src/webcomponents/MediaPlayer) is used
// straight from JSX in MediaLink/PostCard. It is a runtime custom element, so
// TypeScript only needs to be told the tag exists and what attributes it takes;
// they are plain string attributes.
declare global {
  // eslint-disable-next-line @typescript-eslint/no-namespace
  namespace JSX {
    interface IntrinsicElements {
      "media-player": React.DetailedHTMLProps<React.HTMLAttributes<HTMLElement>, HTMLElement> & {
        url?: string;
        kind?: string;
        preferaudio?: string | boolean;
      };
    }
  }
}

export {};
