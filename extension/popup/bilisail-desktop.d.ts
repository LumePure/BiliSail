export type BiliSailConnectionState =
  | "offline"
  | "browser-login-required"
  | "approval-required"
  | "connecting"
  | "connected";

export const BILISAIL_DESKTOP_EXTENSION_ID: string;
export const BILISAIL_DESKTOP_ENDPOINT: Readonly<{ scheme: "http"; host: string; port: number }>;
export function isBiliSailDesktopExtension(): boolean;
export function biliSailConnectionLabel(state: BiliSailConnectionState): string;
export function readBiliSailDesktopConnection(force?: boolean): Promise<{
  state: BiliSailConnectionState;
  token: string | null;
}>;
