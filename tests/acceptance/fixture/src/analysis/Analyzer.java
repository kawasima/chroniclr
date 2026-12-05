package analysis;

import ast.ResolvedNode;
import ast.Type;
import ast.UnresolvedNode;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;

/** Resolves type references of parsed declarations. */
public final class Analyzer {
    private final Map<String, Type> types;

    public Analyzer(Map<String, Type> types) {
        this.types = types;
    }

    public List<ResolvedNode> analyze(List<UnresolvedNode> nodes) {
        List<ResolvedNode> out = new ArrayList<>();
        for (UnresolvedNode n : nodes) {
            Type t = types.get(n.typeRef());
            if (t == null) {
                throw new IllegalStateException("unknown type " + n.typeRef() + " at line " + n.line());
            }
            out.add(new ResolvedNode(n.name(), t, n.line()));
        }
        return out;
    }
}
