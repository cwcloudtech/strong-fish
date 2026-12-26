// Retyped re-export of the react-icons packs the app uses.
//
// react-icons v5 types every icon as `(props) => React.ReactNode`, which the
// JSX element check in @types/react rejects ("cannot be used as a JSX
// component"). The icons are perfectly good function components; only the
// declared return type is too wide. Re-export them here as `FC<IconProps>` so
// a `<FiX />` is a valid JSX component, with one cast in one place instead of a
// suppression at every call site. v5-only packs (fa6) keep working - this is a
// type-only shim, the runtime modules are unchanged. Imported app-wide as
// "icons" (tsconfig baseUrl = src).
import * as Fa from "react-icons/fa";
import * as Fa6 from "react-icons/fa6";
import * as Fi from "react-icons/fi";
import type { FC, SVGProps } from "react";

export type IconProps = SVGProps<SVGSVGElement> & { size?: string | number; title?: string };
type Pack<T> = { [K in keyof T]: FC<IconProps> };

const fa = Fa as unknown as Pack<typeof Fa>;
const fa6 = Fa6 as unknown as Pack<typeof Fa6>;
const fi = Fi as unknown as Pack<typeof Fi>;

export const {
  FiActivity,
  FiAlertTriangle,
  FiArrowDown,
  FiArrowUp,
  FiAward,
  FiBarChart2,
  FiBookOpen,
  FiCalendar,
  FiCheck,
  FiChevronDown,
  FiChevronLeft,
  FiChevronRight,
  FiCopy,
  FiCpu,
  FiDownload,
  FiEdit2,
  FiEdit3,
  FiExternalLink,
  FiEye,
  FiEyeOff,
  FiFileText,
  FiFlag,
  FiGlobe,
  FiGrid,
  FiHeart,
  FiImage,
  FiInfo,
  FiKey,
  FiLink,
  FiList,
  FiLock,
  FiLogOut,
  FiMail,
  FiMapPin,
  FiMenu,
  FiMessageSquare,
  FiMic,
  FiMoon,
  FiMove,
  FiPlayCircle,
  FiPlus,
  FiRefreshCw,
  FiSave,
  FiSearch,
  FiSend,
  FiSettings,
  FiShare2,
  FiShield,
  FiSlash,
  FiSmartphone,
  FiSquare,
  FiSun,
  FiTerminal,
  FiTrash2,
  FiTrendingUp,
  FiUpload,
  FiUploadCloud,
  FiUser,
  FiUserCheck,
  FiUserPlus,
  FiUsers,
  FiVideo,
  FiX,
  FiZap,
} = fi;

export const {
  FaAndroid,
  FaRobot,
} = fa;

export const {
  FaBluesky,
  FaDumbbell,
  FaFacebookF,
  FaInstagram,
  FaTiktok,
  FaXTwitter,
} = fa6;
