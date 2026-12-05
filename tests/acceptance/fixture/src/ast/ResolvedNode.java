package ast;

import java.util.Objects;

/** A declaration after analysis. Its type has been resolved. */
public record ResolvedNode(String name, Type type, int line) {
    public ResolvedNode {
        Objects.requireNonNull(type, "type");
    }

    public String describe() {
        StringBuilder sb = new StringBuilder();
        sb.append(name);
        sb.append(" at line ");
        sb.append(line);
        sb.append(": ");
        sb.append(type.name());
        return sb.toString();
    }
}
