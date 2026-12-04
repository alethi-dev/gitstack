package codesearch

// MaxOutlineDecls caps how many declarations Outline returns: a generated
// file with thousands of top-level constants would make an outline nobody
// can use, and the cap keeps the page small.
const MaxOutlineDecls = 2000

// Outline lists the declarations in src, one file's content, in line order
// and at most MaxOutlineDecls, for the code browser's outline rail. They
// are exactly the declarations symbol search indexes for the file (Path is
// left empty): the same one pattern (declRe, via HeadDeclaration) that
// References uses to tell a definition from a use, with functions and
// types counted at any indentation and constants and variables only at the
// start of a line.
func Outline(src []byte) []Symbol {
	syms := fileSymbols(src, "")
	if len(syms) > MaxOutlineDecls {
		syms = syms[:MaxOutlineDecls]
	}
	return syms
}
