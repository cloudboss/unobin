#include "tree_sitter/parser.h"

#include <stdbool.h>
#include <stddef.h>

enum TokenType {
  BLOCK_TRIPLE_QUOTED_STRING,
  TRIPLE_INTERP_BLOCK_OPEN,
  TRIPLE_INTERP_BLOCK_TEXT,
  TRIPLE_INTERP_BLOCK_CLOSE,
  TRIPLE_INTERP_INLINE_TEXT,
};

static void advance(TSLexer *lexer) {
  lexer->advance(lexer, false);
}

static void skip(TSLexer *lexer) {
  lexer->advance(lexer, true);
}

static bool scan_quote(TSLexer *lexer) {
  if (lexer->lookahead != '\'') {
    return false;
  }
  advance(lexer);
  return true;
}

static bool scan_opening(TSLexer *lexer) {
  if (!scan_quote(lexer) || !scan_quote(lexer) || !scan_quote(lexer)) {
    return false;
  }
  if (lexer->lookahead != '|' &&
      lexer->lookahead != '>' &&
      lexer->lookahead != '\\') {
    return false;
  }
  advance(lexer);
  if (lexer->lookahead == '-') {
    advance(lexer);
  }
  while (lexer->lookahead == ' ' || lexer->lookahead == '\t') {
    advance(lexer);
  }
  if (lexer->lookahead == '\r') {
    advance(lexer);
  }
  if (lexer->lookahead != '\n') {
    return false;
  }
  advance(lexer);
  return true;
}

static bool is_close_follower(int32_t character) {
  return character == 0 ||
         character == '\n' ||
         character == '\r' ||
         character == ' ' ||
         character == '\t' ||
         character == ',' ||
         character == ')' ||
         character == '}' ||
         character == ']' ||
         character == '#';
}

static bool scan_closing_line(TSLexer *lexer) {
  while (lexer->lookahead == ' ' || lexer->lookahead == '\t') {
    advance(lexer);
  }
  if (!scan_quote(lexer) || !scan_quote(lexer) || !scan_quote(lexer)) {
    return false;
  }
  if (!is_close_follower(lexer->lookahead)) {
    return false;
  }
  lexer->mark_end(lexer);
  return true;
}

static bool scan_block_triple_quoted(TSLexer *lexer) {
  if (!scan_opening(lexer)) {
    return false;
  }
  for (;;) {
    if (scan_closing_line(lexer)) {
      lexer->result_symbol = BLOCK_TRIPLE_QUOTED_STRING;
      return true;
    }
    while (lexer->lookahead != 0 && lexer->lookahead != '\n') {
      advance(lexer);
    }
    if (lexer->lookahead == 0) {
      return false;
    }
    advance(lexer);
  }
}

static bool scan_triple_interp_block_body(TSLexer *lexer, bool allow_close) {
  bool has_content = false;
  bool at_line_start = (lexer->get_column(lexer) == 0);

  for (;;) {
    if (at_line_start) {
      unsigned ws = 0;
      while (lexer->lookahead == ' ' || lexer->lookahead == '\t') {
        advance(lexer);
        ws++;
      }
      if (lexer->lookahead == '\'') {
        advance(lexer);
        if (lexer->lookahead == '\'') {
          advance(lexer);
          if (lexer->lookahead == '\'') {
            advance(lexer);
            if (is_close_follower(lexer->lookahead)) {
              if (has_content) {
                lexer->result_symbol = TRIPLE_INTERP_BLOCK_TEXT;
                return true;
              }
              if (allow_close) {
                lexer->mark_end(lexer);
                lexer->result_symbol = TRIPLE_INTERP_BLOCK_CLOSE;
                return true;
              }
              return false;
            }
          }
        }
        has_content = true;
        lexer->mark_end(lexer);
        at_line_start = false;
        continue;
      }
      if (ws > 0) {
        has_content = true;
        lexer->mark_end(lexer);
      }
      at_line_start = false;
    }

    if (lexer->eof(lexer) || lexer->lookahead == 0) {
      if (has_content) {
        lexer->result_symbol = TRIPLE_INTERP_BLOCK_TEXT;
        return true;
      }
      return false;
    }

    if (lexer->lookahead == '\n') {
      advance(lexer);
      has_content = true;
      lexer->mark_end(lexer);
      at_line_start = true;
      continue;
    }

    if (lexer->lookahead == '\\') {
      advance(lexer);
      if (lexer->lookahead == '{') {
        advance(lexer);
        if (lexer->lookahead == '{') {
          advance(lexer);
        }
      }
      has_content = true;
      lexer->mark_end(lexer);
      continue;
    }

    if (lexer->lookahead == '{') {
      advance(lexer);
      if (lexer->lookahead == '{') {
        if (has_content) {
          lexer->result_symbol = TRIPLE_INTERP_BLOCK_TEXT;
          return true;
        }
        return false;
      }
      has_content = true;
      lexer->mark_end(lexer);
      continue;
    }

    advance(lexer);
    has_content = true;
    lexer->mark_end(lexer);
  }
}

static bool scan_triple_interp_inline_text(TSLexer *lexer) {
  bool has_content = false;

  for (;;) {
    if (lexer->eof(lexer) ||
        lexer->lookahead == 0 ||
        lexer->lookahead == '\n' ||
        lexer->lookahead == '\r') {
      if (has_content) {
        lexer->result_symbol = TRIPLE_INTERP_INLINE_TEXT;
        return true;
      }
      return false;
    }

    if (lexer->lookahead == '\\') {
      advance(lexer);
      if (lexer->lookahead == '{') {
        advance(lexer);
        if (lexer->lookahead == '{') {
          advance(lexer);
        }
      }
      has_content = true;
      lexer->mark_end(lexer);
      continue;
    }

    if (lexer->lookahead == '{') {
      advance(lexer);
      if (lexer->lookahead == '{') {
        if (has_content) {
          lexer->result_symbol = TRIPLE_INTERP_INLINE_TEXT;
          return true;
        }
        return false;
      }
      has_content = true;
      lexer->mark_end(lexer);
      continue;
    }

    if (lexer->lookahead == '\'') {
      advance(lexer);
      if (lexer->lookahead == '\'') {
        advance(lexer);
        if (lexer->lookahead == '\'') {
          if (has_content) {
            lexer->result_symbol = TRIPLE_INTERP_INLINE_TEXT;
            return true;
          }
          return false;
        }
      }
      has_content = true;
      lexer->mark_end(lexer);
      continue;
    }

    advance(lexer);
    has_content = true;
    lexer->mark_end(lexer);
  }
}

void *tree_sitter_unobin_external_scanner_create(void) {
  return NULL;
}

void tree_sitter_unobin_external_scanner_destroy(void *payload) {
  (void)payload;
}

unsigned tree_sitter_unobin_external_scanner_serialize(
  void *payload,
  char *buffer
) {
  (void)payload;
  (void)buffer;
  return 0;
}

void tree_sitter_unobin_external_scanner_deserialize(
  void *payload,
  const char *buffer,
  unsigned length
) {
  (void)payload;
  (void)buffer;
  (void)length;
}

bool tree_sitter_unobin_external_scanner_scan(
  void *payload,
  TSLexer *lexer,
  const bool *valid_symbols
) {
  (void)payload;

  bool in_error_recovery =
    valid_symbols[BLOCK_TRIPLE_QUOTED_STRING] &&
    valid_symbols[TRIPLE_INTERP_BLOCK_TEXT];

  if (!in_error_recovery &&
      (valid_symbols[TRIPLE_INTERP_BLOCK_TEXT] ||
       valid_symbols[TRIPLE_INTERP_BLOCK_CLOSE])) {
    return scan_triple_interp_block_body(
      lexer, valid_symbols[TRIPLE_INTERP_BLOCK_CLOSE]);
  }

  if (!in_error_recovery && valid_symbols[TRIPLE_INTERP_INLINE_TEXT]) {
    return scan_triple_interp_inline_text(lexer);
  }

  if (!valid_symbols[BLOCK_TRIPLE_QUOTED_STRING] &&
      !valid_symbols[TRIPLE_INTERP_BLOCK_OPEN]) {
    return false;
  }

  while (lexer->lookahead == ' ' ||
         lexer->lookahead == '\t' ||
         lexer->lookahead == '\n' ||
         lexer->lookahead == '\r') {
    skip(lexer);
  }

  if (lexer->lookahead == '\'' && valid_symbols[BLOCK_TRIPLE_QUOTED_STRING]) {
    return scan_block_triple_quoted(lexer);
  }

  if (lexer->lookahead == '$' && valid_symbols[TRIPLE_INTERP_BLOCK_OPEN]) {
    advance(lexer);
    if (!scan_opening(lexer)) {
      return false;
    }
    lexer->mark_end(lexer);
    lexer->result_symbol = TRIPLE_INTERP_BLOCK_OPEN;
    return true;
  }

  return false;
}
