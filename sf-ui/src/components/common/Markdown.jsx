import ReactMarkdown from "react-markdown";
import { FiDownload } from "react-icons/fi";

// A link the assistant posts to a file it generated (a fitness/health or a
// training-session export) points at the API's /ai-downloads/ endpoint. Those
// files are short-lived - the server expires them on a TTL - so such a link is
// rendered as a download button rather than a plain link. Everything else is
// ordinary Markdown.
const isDownloadHref = (href) => typeof href === "string" && href.includes("/ai-downloads/");

const downloadStyle = {
  display: "inline-flex",
  alignItems: "center",
  gap: "0.4em",
  padding: "0.35em 0.75em",
  borderRadius: "8px",
  border: "1px solid currentColor",
  textDecoration: "none",
  fontWeight: 600,
};

// Renders one anchor: a download chip for a generated file, an ordinary link
// (new tab, safe rel) otherwise. `node` is dropped so it never reaches the DOM.
const renderAnchor = ({ node, href, children, ...props }) => {
  if (isDownloadHref(href)) {
    return (
      <a href={href} target="_blank" rel="noopener noreferrer" style={downloadStyle}>
        <FiDownload aria-hidden="true" />
        {children}
      </a>
    );
  }
  return (
    <a href={href} target="_blank" rel="noopener noreferrer" {...props}>
      {children}
    </a>
  );
};

// Markdown renders an assistant answer, turning the temporary download links it
// posts into download buttons. A drop-in for a bare <ReactMarkdown>.
export default function Markdown({ children }) {
  return <ReactMarkdown components={{ a: renderAnchor }}>{children || ""}</ReactMarkdown>;
}
