import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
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

// A table rendered in a horizontally scrollable wrapper, so a wide roster (one
// column per thing a coach wants to see) does not overflow a narrow chat bubble.
const renderTable = ({ node, ...props }) => (
  <div className="sf-markdown-table-wrapper">
    <table {...props} />
  </div>
);

// Markdown renders an assistant answer. GitHub-flavored (remark-gfm) so the
// coach's roster and session tables draw as tables, task lists and strikethrough
// render, and bare URLs autolink. Temporary download links it posts become
// download buttons. A drop-in for a bare <ReactMarkdown>.
export default function Markdown({ children }) {
  return (
    <div className="sf-markdown">
      <ReactMarkdown remarkPlugins={[remarkGfm]} components={{ a: renderAnchor, table: renderTable }}>
        {children || ""}
      </ReactMarkdown>
    </div>
  );
}
