package ast;

/** A declaration as the parser produced it. Its type is only a name and may not exist. */
public record UnresolvedNode(String name, String typeRef, int line) {
    public String describe() {
        StringBuilder sb = new StringBuilder();
        sb.append(name);
        sb.append(" at line ");
        sb.append(line);
        sb.append(": ");
        sb.append(typeRef);
        return sb.toString();
    }
}
