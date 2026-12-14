import 'package:flutter/material.dart';

import '../theme.dart';

/// The model's answers, which arrive as markdown.
///
/// A small renderer rather than a markdown package: what the coach skill
/// produces is headings, bullets, bold, the odd italic — and, for a coach's
/// roster or a session, GitHub-flavored tables. A full CommonMark engine would
/// be a dependency to keep up to date for a handful of constructs, so these are
/// drawn by hand and anything else is shown as what it says: an unknown marker
/// is stripped rather than printed, so the worst case is plain prose.
class MarkdownText extends StatelessWidget {
  final String text;
  final TextStyle? style;

  const MarkdownText(this.text, {super.key, this.style});

  @override
  Widget build(BuildContext context) {
    final colors = AppColors.of(context);
    final base = style ?? Theme.of(context).textTheme.bodyMedium ?? const TextStyle();

    final lines = text.split('\n');
    final blocks = <Widget>[];
    for (var i = 0; i < lines.length; i++) {
      final line = lines[i].trim();

      // A table is a row, a dashes-and-colons separator, then its body rows. It
      // is caught before the blank/heading/bullet handling because its lines
      // would each otherwise read as ordinary prose with stray pipes.
      if (_containsPipe(line) &&
          i + 1 < lines.length &&
          _isTableSeparator(lines[i + 1].trim())) {
        final header = _cells(line);
        final body = <List<String>>[];
        var j = i + 2;
        while (j < lines.length) {
          final row = lines[j].trim();
          if (!_containsPipe(row) || _isTableSeparator(row)) break;
          body.add(_cells(row));
          j++;
        }
        blocks.add(_table(header, body, base, colors));
        i = j - 1;
        continue;
      }

      if (line.isEmpty) {
        // One gap between paragraphs, never a run of them: a model that
        // leaves three blank lines should not leave three on screen.
        if (blocks.isNotEmpty) blocks.add(const SizedBox(height: 8));
        continue;
      }

      if (line.startsWith('#')) {
        blocks.add(Padding(
          padding: const EdgeInsets.only(top: 2, bottom: 2),
          child: Text(
            _inline(line.replaceFirst(RegExp(r'^#+\s*'), '')),
            style: base.copyWith(fontWeight: FontWeight.w700, color: colors.text),
          ),
        ));
        continue;
      }

      final bullet = RegExp(r'^[-*]\s+').firstMatch(line);
      if (bullet != null) {
        blocks.add(Padding(
          padding: const EdgeInsets.only(left: 2, bottom: 2),
          child: Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text('•  ', style: base),
              Expanded(child: _rich(_inline(line.substring(bullet.end)), base, colors)),
            ],
          ),
        ));
        continue;
      }

      blocks.add(_rich(_inline(line), base, colors));
    }

    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      mainAxisSize: MainAxisSize.min,
      children: blocks,
    );
  }

  /// Strips the markers this renderer does not draw as emphasis, so none of
  /// them is left on screen as punctuation.
  String _inline(String value) => value.replaceAll('`', '').replaceAll('~~', '');

  /// A line with its **bold** runs drawn bold. Split on the marker rather than
  /// parsed: bold is the only inline the skill asks for, and an unmatched
  /// marker simply leaves the rest of the line plain.
  Widget _rich(String line, TextStyle base, AppColors colors) {
    final parts = line.split('**');
    return Text.rich(
      TextSpan(
        children: [
          for (var i = 0; i < parts.length; i++)
            TextSpan(
              text: parts[i],
              style: i.isOdd ? base.copyWith(fontWeight: FontWeight.w700) : base,
            ),
        ],
      ),
      style: base.copyWith(color: colors.text),
    );
  }

  /// True once a line carries a cell separator at all — the cheap first test
  /// before the stricter separator-row check decides it is really a table.
  bool _containsPipe(String line) => line.contains('|');

  /// A GitHub table's second line: every cell is dashes with optional alignment
  /// colons (`---`, `:--`, `--:`, `:-:`), and there is at least one cell.
  bool _isTableSeparator(String line) {
    if (!_containsPipe(line)) return false;
    final cells = _cells(line);
    if (cells.isEmpty) return false;
    final dashes = RegExp(r'^:?-{1,}:?$');
    for (final cell in cells) {
      if (!dashes.hasMatch(cell)) return false;
    }
    return true;
  }

  /// One row split into its trimmed cells. Leading and trailing pipes are
  /// dropped, and an escaped `\|` is kept as a literal pipe inside a cell.
  List<String> _cells(String line) {
    var s = line.trim();
    if (s.startsWith('|')) s = s.substring(1);
    if (s.endsWith('|') && !s.endsWith('\\|')) s = s.substring(0, s.length - 1);
    const sentinel = '\u0000';
    return s
        .replaceAll('\\|', sentinel)
        .split('|')
        .map((c) => c.replaceAll(sentinel, '|').trim())
        .toList();
  }

  /// A markdown table drawn as a bordered grid, scrollable sideways so a wide
  /// roster does not overflow the chat bubble. Short rows are padded and long
  /// ones trimmed to the header's column count, so every row lines up.
  Widget _table(List<String> header, List<List<String>> body, TextStyle base, AppColors colors) {
    final cols = header.length;
    if (cols == 0) return const SizedBox.shrink();

    List<Widget> rowCells(List<String> row, bool head) => [
          for (var c = 0; c < cols; c++)
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
              child: _rich(
                _inline(c < row.length ? row[c] : ''),
                head ? base.copyWith(fontWeight: FontWeight.w700) : base,
                colors,
              ),
            ),
        ];

    final side = BorderSide(color: colors.border);
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 4),
      child: SingleChildScrollView(
        scrollDirection: Axis.horizontal,
        child: Container(
          decoration: BoxDecoration(
            border: Border.all(color: colors.border),
            borderRadius: BorderRadius.circular(10),
          ),
          clipBehavior: Clip.antiAlias,
          child: Table(
            defaultColumnWidth: const IntrinsicColumnWidth(),
            border: TableBorder(horizontalInside: side, verticalInside: side),
            children: [
              TableRow(
                decoration: BoxDecoration(color: colors.backgroundMuted),
                children: rowCells(header, true),
              ),
              for (final row in body) TableRow(children: rowCells(row, false)),
            ],
          ),
        ),
      ),
    );
  }
}
