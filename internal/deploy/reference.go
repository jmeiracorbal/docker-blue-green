package deploy

import (
    "errors"
    "strings"

    "github.com/distribution/reference"
)

// parseImageReference is the single immutable reference contract used by
// manifest admission, runtime verification, pull observation and cleanup.
// Docker's reference parser owns registry and Docker Hub normalization.
func parseImageReference(raw string)(key,digest string,err error){
    named,err:=reference.ParseNormalizedNamed(raw)
    if err!=nil{return "","",errors.New("invalid immutable image reference")}
    digested,ok:=named.(reference.Canonical)
    if !ok||digested.Digest().Algorithm().String()!="sha256"{
        return "","",errors.New("image must be pinned to a sha256 digest")
    }
    canonical,err:=reference.WithDigest(reference.TrimNamed(named),digested.Digest())
    if err!=nil{return "","",errors.New("invalid immutable image reference")}
    return canonical.String(),digested.Digest().String(),nil
}

func validLocalImageID(id string)bool{
    return strings.HasPrefix(id,"sha256:")&&bundleIDPattern.MatchString(strings.TrimPrefix(id,"sha256:"))
}
