import 'package:flutter/gestures.dart';
import 'package:flutter/material.dart';

import '../theme.dart';
import 'media_player.dart';

/// Any http(s) run up to the next whitespace - the same pattern the web
/// frontend linkifies with, so a post reads the same on both.
final _urlPattern = RegExp(r'https?://[^\s]+');

/// Punctuation, straight and curly, that ends a sentence rather than a URL - so
/// a URL wrapped in "…" has the closing quote kept out of the target.
const _trailing = '.,;:!?)]}"\'”’»«';

/// Renders [text] with any http(s) URL turned into a tappable link.
///
/// Tapping opens the URL in the in-app web view rather than handing it to the
/// browser: it is the same page the media player opens, and staying in the app
/// means the reader comes back to the feed where they left it.
///
/// Trailing punctuation is kept out of the target, so "see https://x.com."
/// doesn't try to open a URL ending in a period.
///
/// With [openVideoInScreen] (and a [baseUrl]), a link to a recognised video
/// also gets a play button beside it that opens the clip on its own screen -
/// the mobile counterpart of the web player-in-a-modal. The link stays tappable
/// either way. Off by default: the feed embeds videos inline, so only the
/// compact places, like a set's comment, turn it on.
class LinkifiedText extends StatefulWidget {
  final String text;
  final TextStyle? style;
  final bool openVideoInScreen;

  /// Where a framed embed claims to be served from - the app's own frontend.
  /// Required when [openVideoInScreen] is set.
  final String? baseUrl;

  const LinkifiedText(
    this.text, {
    super.key,
    this.style,
    this.openVideoInScreen = false,
    this.baseUrl,
  });

  @override
  State<LinkifiedText> createState() => _LinkifiedTextState();
}

class _LinkifiedTextState extends State<LinkifiedText> {
  final List<TapGestureRecognizer> _recognizers = [];

  @override
  void dispose() {
    _disposeRecognizers();
    super.dispose();
  }

  /// A recognizer holds a gesture arena entry; dropping one without disposing
  /// it leaks, which is why the previous batch goes before every rebuild.
  void _disposeRecognizers() {
    for (final recognizer in _recognizers) {
      recognizer.dispose();
    }
    _recognizers.clear();
  }

  @override
  Widget build(BuildContext context) {
    _disposeRecognizers();
    final colors = AppColors.of(context);
    final text = widget.text;
    final spans = <InlineSpan>[];
    var start = 0;

    for (final match in _urlPattern.allMatches(text)) {
      if (match.start > start) {
        spans.add(TextSpan(text: text.substring(start, match.start)));
      }

      var url = match.group(0)!;
      var tail = '';
      while (url.isNotEmpty && _trailing.contains(url[url.length - 1])) {
        tail = url[url.length - 1] + tail;
        url = url.substring(0, url.length - 1);
      }

      // An empty match is punctuation only - nothing to link to.
      if (url.isEmpty) {
        spans.add(TextSpan(text: tail));
        start = match.end;
        continue;
      }

      final target = url;
      final recognizer = TapGestureRecognizer()
        ..onTap = () => Navigator.of(context).push(
              MaterialPageRoute(builder: (_) => WebViewPage(url: target)),
            );
      _recognizers.add(recognizer);

      spans.add(TextSpan(
        text: url,
        // Colour alone, no underline: a feed of posts full of underlined URLs
        // reads as noise, and this matches how the web frontend draws them.
        style: TextStyle(color: colors.primary),
        recognizer: recognizer,
      ));
      if (widget.openVideoInScreen && widget.baseUrl != null && isEmbeddableVideo(target)) {
        spans.add(WidgetSpan(
          alignment: PlaceholderAlignment.middle,
          child: GestureDetector(
            onTap: () => Navigator.of(context).push(
              MaterialPageRoute(builder: (_) => VideoScreen(url: target, baseUrl: widget.baseUrl!)),
            ),
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 3),
              child: Icon(Icons.play_circle_outline, size: 20, color: colors.primary),
            ),
          ),
        ));
      }
      if (tail.isNotEmpty) spans.add(TextSpan(text: tail));
      start = match.end;
    }

    if (start < text.length) spans.add(TextSpan(text: text.substring(start)));

    return Text.rich(TextSpan(style: widget.style ?? DefaultTextStyle.of(context).style, children: spans));
  }
}
