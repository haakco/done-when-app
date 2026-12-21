/// Match the slug grammar in the meeting schema.
public func isValidSlug(_ slug: String) -> Bool {
    slug.wholeMatch(of: /[a-z0-9]+(?:-[a-z0-9]+)*/) != nil
}

@discardableResult
public func validateSlug(_ slug: String, line: Int, errors: inout [ParseError]) -> Bool {
    if !isValidSlug(slug) {
        errors.append(ParseError(line: line, message: #"Invalid slug "\#(slug)": must match [a-z0-9]+(-[a-z0-9]+)*"#))
        return false
    }
    return true
}
